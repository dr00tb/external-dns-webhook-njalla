// Package provider implements the external-dns provider interface on top of
// the Njalla API.
package provider

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	log "github.com/sirupsen/logrus"
	"sigs.k8s.io/external-dns/endpoint"
	"sigs.k8s.io/external-dns/plan"
	extprovider "sigs.k8s.io/external-dns/provider"

	"github.com/dr00tb/external-dns-webhook-njalla/internal/njalla"
)

// validTTLs are the only TTL values Njalla accepts, in ascending order.
var validTTLs = []int{60, 300, 900, 3600, 10800, 21600, 86400}

// supportedTypes are the record types this provider manages.
var supportedTypes = []string{
	endpoint.RecordTypeA,
	endpoint.RecordTypeAAAA,
	endpoint.RecordTypeCNAME,
	endpoint.RecordTypeTXT,
	endpoint.RecordTypeMX,
	endpoint.RecordTypeSRV,
}

// API is the subset of the Njalla client the provider needs.
type API interface {
	ListDomains(ctx context.Context) ([]njalla.Domain, error)
	ListRecords(ctx context.Context, domain string) ([]njalla.Record, error)
	AddRecord(ctx context.Context, domain string, r njalla.Record) (njalla.Record, error)
	EditRecord(ctx context.Context, domain string, r njalla.Record) error
	RemoveRecord(ctx context.Context, domain string, id njalla.ID) error
}

// Provider is an external-dns provider backed by Njalla.
type Provider struct {
	extprovider.BaseProvider
	api          API
	domainFilter *endpoint.DomainFilter
	defaultTTL   int
	dryRun       bool
}

// New returns a Njalla provider. defaultTTL is used for endpoints that do not
// request a TTL and is rounded up to a value Njalla accepts.
func New(api API, domainFilter *endpoint.DomainFilter, defaultTTL int, dryRun bool) *Provider {
	if domainFilter == nil {
		domainFilter = endpoint.NewDomainFilter(nil)
	}
	return &Provider{api: api, domainFilter: domainFilter, defaultTTL: SnapTTL(defaultTTL), dryRun: dryRun}
}

// SnapTTL rounds ttl up to the nearest TTL Njalla accepts.
func SnapTTL(ttl int) int {
	for _, v := range validTTLs {
		if ttl <= v {
			return v
		}
	}
	return validTTLs[len(validTTLs)-1]
}

// GetDomainFilter returns the configured domain filter.
func (p *Provider) GetDomainFilter() endpoint.DomainFilterInterface { return p.domainFilter }

// AdjustEndpoints rounds requested TTLs to values Njalla accepts, so that the
// plan does not see a permanent difference between desired and actual state.
func (p *Provider) AdjustEndpoints(eps []*endpoint.Endpoint) ([]*endpoint.Endpoint, error) {
	for _, ep := range eps {
		if ep.RecordTTL.IsConfigured() {
			ep.RecordTTL = endpoint.TTL(SnapTTL(int(ep.RecordTTL)))
		}
	}
	return eps, nil
}

// zones returns the names of the account's domains matching the domain filter.
func (p *Provider) zones(ctx context.Context) ([]string, error) {
	domains, err := p.api.ListDomains(ctx)
	if err != nil {
		return nil, err
	}
	var zones []string
	for _, d := range domains {
		name := normalizeName(d.Name)
		if p.domainFilter.Match(name) {
			zones = append(zones, name)
		}
	}
	return zones, nil
}

// Records returns all managed-type records of all matching domains.
func (p *Provider) Records(ctx context.Context) ([]*endpoint.Endpoint, error) {
	zones, err := p.zones(ctx)
	if err != nil {
		return nil, err
	}
	var eps []*endpoint.Endpoint
	for _, zone := range zones {
		records, err := p.api.ListRecords(ctx, zone)
		if err != nil {
			return nil, err
		}
		index := map[endpoint.EndpointKey]*endpoint.Endpoint{}
		for _, r := range records {
			if !slices.Contains(supportedTypes, r.Type) {
				continue
			}
			key := endpoint.EndpointKey{DNSName: fqdn(r.Name, zone), RecordType: r.Type}
			if ep, ok := index[key]; ok {
				ep.Targets = append(ep.Targets, recordTarget(r))
				continue
			}
			ep := endpoint.NewEndpointWithTTL(key.DNSName, r.Type, endpoint.TTL(r.TTL), recordTarget(r))
			if ep == nil { // rejected by external-dns validation
				continue
			}
			index[key] = ep
			eps = append(eps, ep)
		}
	}
	return eps, nil
}

// ApplyChanges applies the plan. Deletions run first so that a name can
// change type (for example A to CNAME) within a single plan.
func (p *Provider) ApplyChanges(ctx context.Context, changes *plan.Changes) error {
	if changes == nil || len(changes.Create)+len(changes.UpdateNew)+len(changes.Delete) == 0 {
		return nil
	}
	zones, err := p.zones(ctx)
	if err != nil {
		return err
	}
	st := &applyState{p: p, zones: zones, records: map[string][]njalla.Record{}}

	var errs []error
	for _, ep := range changes.Delete {
		errs = append(errs, st.apply(ctx, ep, true))
	}
	for _, ep := range changes.UpdateNew {
		errs = append(errs, st.apply(ctx, ep, false))
	}
	for _, ep := range changes.Create {
		errs = append(errs, st.apply(ctx, ep, false))
	}
	return errors.Join(errs...)
}

// applyState caches each zone's records for the duration of one ApplyChanges.
type applyState struct {
	p       *Provider
	zones   []string
	records map[string][]njalla.Record
}

func (s *applyState) zoneRecords(ctx context.Context, zone string) ([]njalla.Record, error) {
	if recs, ok := s.records[zone]; ok {
		return recs, nil
	}
	recs, err := s.p.api.ListRecords(ctx, zone)
	if err != nil {
		return nil, err
	}
	s.records[zone] = recs
	return recs, nil
}

// apply makes the records for ep's name and type match ep's targets, or
// removes ep's targets when remove is set.
func (s *applyState) apply(ctx context.Context, ep *endpoint.Endpoint, remove bool) error {
	p := s.p
	if !slices.Contains(supportedTypes, ep.RecordType) {
		log.Warnf("Skipping %s %s: record type is not supported", ep.RecordType, ep.DNSName)
		return nil
	}
	dnsName := normalizeName(ep.DNSName)
	zone := findZone(s.zones, dnsName)
	if zone == "" {
		log.Debugf("Skipping %s %s: no matching Njalla domain", ep.RecordType, ep.DNSName)
		return nil
	}
	all, err := s.zoneRecords(ctx, zone)
	if err != nil {
		return err
	}
	name := relativeName(dnsName, zone)

	// Split the zone's records into the ones for this name and type, and the rest.
	var existing, rest []njalla.Record
	for _, r := range all {
		if r.Type == ep.RecordType && relativeName(fqdn(r.Name, zone), zone) == name {
			existing = append(existing, r)
		} else {
			rest = append(rest, r)
		}
	}

	var desired []string
	for _, t := range ep.Targets {
		if c := canonicalTarget(ep.RecordType, t); !slices.Contains(desired, c) {
			desired = append(desired, c)
		}
	}

	var keep, stale []njalla.Record
	var missing []string
	if remove {
		for _, r := range existing {
			if len(desired) == 0 || slices.Contains(desired, canonicalTarget(r.Type, recordTarget(r))) {
				stale = append(stale, r)
			} else {
				keep = append(keep, r)
			}
		}
	} else {
		ttl := p.defaultTTL
		if ep.RecordTTL.IsConfigured() {
			ttl = SnapTTL(int(ep.RecordTTL))
		}
		seen := map[string]bool{}
		for _, r := range existing {
			c := canonicalTarget(r.Type, recordTarget(r))
			if !slices.Contains(desired, c) || seen[c] {
				stale = append(stale, r)
				continue
			}
			seen[c] = true
			keep = append(keep, r)
		}
		for _, c := range desired {
			if !seen[c] {
				missing = append(missing, c)
			}
		}

		// Fix the TTL of records that are otherwise correct.
		for i, r := range keep {
			if int(r.TTL) == ttl {
				continue
			}
			r.TTL = njalla.Int(ttl)
			if err := s.edit(ctx, zone, r); err != nil {
				return s.finish(zone, rest, keep, stale, err)
			}
			keep[i] = r
		}
		// Rewrite stale records in place where possible: one call, no gap.
		for len(stale) > 0 && len(missing) > 0 {
			r, err := buildRecord(name, ep.RecordType, missing[0], ttl)
			if err != nil {
				return s.finish(zone, rest, keep, stale, err)
			}
			r.ID = stale[0].ID
			if err := s.edit(ctx, zone, r); err != nil {
				return s.finish(zone, rest, keep, stale, err)
			}
			keep, stale, missing = append(keep, r), stale[1:], missing[1:]
		}
		for _, target := range missing {
			r, err := buildRecord(name, ep.RecordType, target, ttl)
			if err != nil {
				return s.finish(zone, rest, keep, stale, err)
			}
			log.Infof("Creating %s %s -> %s (ttl %d) in %s", r.Type, dnsName, target, ttl, zone)
			if !p.dryRun {
				if r, err = p.api.AddRecord(ctx, zone, r); err != nil {
					return s.finish(zone, rest, keep, stale, err)
				}
			}
			keep = append(keep, r)
		}
	}

	for len(stale) > 0 {
		r := stale[0]
		log.Infof("Deleting %s %s -> %s in %s", r.Type, dnsName, recordTarget(r), zone)
		if !p.dryRun {
			if err := p.api.RemoveRecord(ctx, zone, r.ID); err != nil {
				return s.finish(zone, rest, keep, stale, err)
			}
		}
		stale = stale[1:]
	}
	return s.finish(zone, rest, keep, stale, nil)
}

// finish stores the zone's resulting records back into the cache.
func (s *applyState) finish(zone string, rest, keep, stale []njalla.Record, err error) error {
	s.records[zone] = slices.Concat(rest, keep, stale)
	return err
}

func (s *applyState) edit(ctx context.Context, zone string, r njalla.Record) error {
	log.Infof("Updating %s %s -> %s (ttl %d) in %s", r.Type, fqdn(r.Name, zone), recordTarget(r), r.TTL, zone)
	if s.p.dryRun {
		return nil
	}
	return s.p.api.EditRecord(ctx, zone, r)
}

// buildRecord converts a canonical external-dns target into a Njalla record.
func buildRecord(name, recordType, target string, ttl int) (njalla.Record, error) {
	r := njalla.Record{Name: name, Type: recordType, Content: target, TTL: njalla.Int(ttl)}
	var numbers []*njalla.Int
	switch recordType {
	case endpoint.RecordTypeMX: // "<priority> <host>"
		numbers = []*njalla.Int{new(njalla.Int)}
		r.Prio = numbers[0]
	case endpoint.RecordTypeSRV: // "<priority> <weight> <port> <host>"
		numbers = []*njalla.Int{new(njalla.Int), new(njalla.Int), new(njalla.Int)}
		r.Prio, r.Weight, r.Port = numbers[0], numbers[1], numbers[2]
	default:
		return r, nil
	}
	fields := strings.Fields(target)
	if len(fields) != len(numbers)+1 {
		return r, fmt.Errorf("invalid %s target %q for %s", recordType, target, name)
	}
	for i, n := range numbers {
		v, err := strconv.ParseUint(fields[i], 10, 16)
		if err != nil {
			return r, fmt.Errorf("invalid %s target %q for %s: %q is not a number", recordType, target, name, fields[i])
		}
		*n = njalla.Int(v)
	}
	r.Content = fields[len(numbers)]
	return r, nil
}

// recordTarget renders a Njalla record as an external-dns target.
func recordTarget(r njalla.Record) string {
	num := func(n *njalla.Int) int {
		if n == nil {
			return 0
		}
		return int(*n)
	}
	switch r.Type {
	case endpoint.RecordTypeMX:
		return fmt.Sprintf("%d %s", num(r.Prio), r.Content)
	case endpoint.RecordTypeSRV:
		// external-dns requires the SRV host to end with a dot.
		return fmt.Sprintf("%d %d %d %s.", num(r.Prio), num(r.Weight), num(r.Port), strings.TrimSuffix(r.Content, "."))
	}
	return r.Content
}

// canonicalTarget normalises a target so that equivalent spellings compare equal.
func canonicalTarget(recordType, target string) string {
	switch recordType {
	case endpoint.RecordTypeTXT:
		// external-dns wraps TXT values in quotes; Njalla stores the bare value.
		if len(target) >= 2 && strings.HasPrefix(target, `"`) && strings.HasSuffix(target, `"`) {
			return target[1 : len(target)-1]
		}
		return target
	case endpoint.RecordTypeCNAME:
		return normalizeName(target)
	case endpoint.RecordTypeMX, endpoint.RecordTypeSRV:
		return strings.Join(strings.Fields(normalizeName(target)), " ")
	case endpoint.RecordTypeAAAA:
		return strings.ToLower(target)
	}
	return target
}

func normalizeName(name string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
}

// findZone returns the longest zone that dnsName belongs to, or "".
func findZone(zones []string, dnsName string) string {
	best := ""
	for _, z := range zones {
		if (dnsName == z || strings.HasSuffix(dnsName, "."+z)) && len(z) > len(best) {
			best = z
		}
	}
	return best
}

// relativeName converts a FQDN into the name Njalla uses inside a zone.
func relativeName(dnsName, zone string) string {
	if dnsName == zone {
		return "@"
	}
	return strings.TrimSuffix(dnsName, "."+zone)
}

// fqdn converts a Njalla record name into a FQDN.
func fqdn(name, zone string) string {
	name = normalizeName(name)
	if name == "" || name == "@" {
		return zone
	}
	return name + "." + zone
}
