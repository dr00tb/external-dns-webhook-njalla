package provider

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"

	"sigs.k8s.io/external-dns/endpoint"
	"sigs.k8s.io/external-dns/plan"

	"github.com/dr00tb/external-dns-webhook-njalla/internal/njalla"
)

type fakeAPI struct {
	domains []string
	records map[string][]njalla.Record
	nextID  int
	calls   []string
	failAdd bool
}

func (f *fakeAPI) ListDomains(context.Context) ([]njalla.Domain, error) {
	var out []njalla.Domain
	for _, d := range f.domains {
		out = append(out, njalla.Domain{Name: d, Status: "active"})
	}
	return out, nil
}

func (f *fakeAPI) ListRecords(_ context.Context, domain string) ([]njalla.Record, error) {
	f.calls = append(f.calls, "list "+domain)
	return slices.Clone(f.records[domain]), nil
}

func (f *fakeAPI) AddRecord(_ context.Context, domain string, r njalla.Record) (njalla.Record, error) {
	if f.failAdd {
		return r, errors.New("boom")
	}
	f.nextID++
	r.ID = njalla.ID(fmt.Sprintf("new%d", f.nextID))
	f.calls = append(f.calls, "add "+describe(r))
	f.records[domain] = append(f.records[domain], r)
	return r, nil
}

func (f *fakeAPI) EditRecord(_ context.Context, domain string, r njalla.Record) error {
	f.calls = append(f.calls, "edit "+describe(r))
	for i, old := range f.records[domain] {
		if old.ID == r.ID {
			f.records[domain][i] = r
			return nil
		}
	}
	return errors.New("no such record")
}

func (f *fakeAPI) RemoveRecord(_ context.Context, domain string, id njalla.ID) error {
	f.calls = append(f.calls, "remove "+string(id))
	n := len(f.records[domain])
	f.records[domain] = slices.DeleteFunc(f.records[domain], func(r njalla.Record) bool { return r.ID == id })
	if len(f.records[domain]) == n {
		return errors.New("no such record")
	}
	return nil
}

func describe(r njalla.Record) string {
	s := fmt.Sprintf("%s %s %s %s ttl=%d", r.ID, r.Name, r.Type, r.Content, r.TTL)
	if r.Prio != nil {
		s += fmt.Sprintf(" prio=%d", *r.Prio)
	}
	if r.Weight != nil {
		s += fmt.Sprintf(" weight=%d port=%d", *r.Weight, *r.Port)
	}
	return s
}

// mutations returns the non-list calls.
func (f *fakeAPI) mutations() []string {
	var out []string
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "list ") {
			out = append(out, c)
		}
	}
	return out
}

func rec(id, name, typ, content string, ttl int) njalla.Record {
	return njalla.Record{ID: njalla.ID(id), Name: name, Type: typ, Content: content, TTL: njalla.Int(ttl)}
}

func newFake() *fakeAPI {
	return &fakeAPI{
		domains: []string{"example.com", "sub.example.com", "other.org"},
		records: map[string][]njalla.Record{
			"example.com": {
				rec("1", "@", "A", "1.1.1.1", 300),
				rec("2", "www", "A", "1.1.1.1", 300),
				rec("3", "www", "A", "2.2.2.2", 300),
				rec("4", "alias", "CNAME", "www.example.com", 3600),
				rec("5", "txt", "TXT", "heritage=external-dns", 300),
				{ID: "6", Name: "@", Type: "MX", Content: "mail.example.com", TTL: 300, Prio: new(njalla.Int(10))},
				rec("7", "dyn", "Dynamic", "", 60),
				{ID: "8", Name: "_sip._tcp", Type: "SRV", Content: "sip.example.com", TTL: 300,
					Prio: new(njalla.Int(10)), Weight: new(njalla.Int(5)), Port: new(njalla.Int(5060))},
			},
			"sub.example.com": {rec("20", "deep", "A", "9.9.9.9", 60)},
			"other.org":       {rec("30", "@", "A", "3.3.3.3", 300)},
		},
	}
}

func assertEqual(t *testing.T, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("got:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func TestRecords(t *testing.T) {
	p := New(newFake(), endpoint.NewDomainFilter([]string{"example.com"}), 300, false)
	eps, err := p.Records(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, ep := range eps {
		got = append(got, fmt.Sprintf("%s %s %v %d", ep.DNSName, ep.RecordType, []string(ep.Targets), ep.RecordTTL))
	}
	sort.Strings(got)
	assertEqual(t, got, []string{
		"_sip._tcp.example.com SRV [10 5 5060 sip.example.com.] 300",
		"alias.example.com CNAME [www.example.com] 3600",
		"deep.sub.example.com A [9.9.9.9] 60",
		"example.com A [1.1.1.1] 300",
		"example.com MX [10 mail.example.com] 300",
		"txt.example.com TXT [heritage=external-dns] 300",
		"www.example.com A [1.1.1.1 2.2.2.2] 300",
	})
}

func TestApplyCreate(t *testing.T) {
	f := newFake()
	p := New(f, nil, 300, false)
	err := p.ApplyChanges(context.Background(), &plan.Changes{Create: []*endpoint.Endpoint{
		endpoint.NewEndpoint("new.example.com", "A", "4.4.4.4", "5.5.5.5"),
		endpoint.NewEndpointWithTTL("example.com", "TXT", 100, `"v=spf1 -all"`),
		endpoint.NewEndpoint("deep2.sub.example.com", "CNAME", "Target.Example.com."),
		endpoint.NewEndpoint("mx.example.com", "MX", "20 mail.example.com"),
		endpoint.NewEndpoint("nomatch.net", "A", "6.6.6.6"),
		endpoint.NewEndpoint("_http._tcp.example.com", "SRV", "0 1 80 X.example.com."),
		endpoint.NewEndpoint("ns.example.com", "NS", "ns1.example.net"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	assertEqual(t, f.mutations(), []string{
		"add new1 new A 4.4.4.4 ttl=300",
		"add new2 new A 5.5.5.5 ttl=300",
		"add new3 @ TXT v=spf1 -all ttl=300",
		"add new4 deep2 CNAME target.example.com ttl=300",
		"add new5 mx MX mail.example.com ttl=300 prio=20",
		"add new6 _http._tcp SRV x.example.com ttl=300 prio=0 weight=1 port=80",
	})
}

func TestApplyCreateIsIdempotent(t *testing.T) {
	f := newFake()
	p := New(f, nil, 300, false)
	err := p.ApplyChanges(context.Background(), &plan.Changes{Create: []*endpoint.Endpoint{
		endpoint.NewEndpoint("www.example.com", "A", "1.1.1.1", "2.2.2.2"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	assertEqual(t, f.mutations(), nil)
}

func TestApplyUpdate(t *testing.T) {
	f := newFake()
	p := New(f, nil, 300, false)
	err := p.ApplyChanges(context.Background(), &plan.Changes{
		UpdateOld: []*endpoint.Endpoint{endpoint.NewEndpoint("www.example.com", "A", "1.1.1.1", "2.2.2.2")},
		UpdateNew: []*endpoint.Endpoint{
			// keep 1.1.1.1 (new ttl), replace 2.2.2.2 in place, add a third
			endpoint.NewEndpointWithTTL("www.example.com", "A", 3000, "1.1.1.1", "7.7.7.7", "8.8.8.8"),
			// shrink to nothing but a different target
			endpoint.NewEndpoint("alias.example.com", "CNAME", "elsewhere.example.com"),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertEqual(t, f.mutations(), []string{
		"edit 2 www A 1.1.1.1 ttl=3600",
		"edit 3 www A 7.7.7.7 ttl=3600",
		"add new1 www A 8.8.8.8 ttl=3600",
		"edit 4 alias CNAME elsewhere.example.com ttl=300",
	})
}

func TestApplyUpdateRemovesSurplus(t *testing.T) {
	f := newFake()
	p := New(f, nil, 300, false)
	err := p.ApplyChanges(context.Background(), &plan.Changes{UpdateNew: []*endpoint.Endpoint{
		endpoint.NewEndpoint("www.example.com", "A", "2.2.2.2"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	assertEqual(t, f.mutations(), []string{"remove 2"})
}

func TestApplyDelete(t *testing.T) {
	f := newFake()
	p := New(f, nil, 300, false)
	err := p.ApplyChanges(context.Background(), &plan.Changes{Delete: []*endpoint.Endpoint{
		endpoint.NewEndpoint("www.example.com", "A", "2.2.2.2"),
		endpoint.NewEndpoint("example.com", "MX", "10 mail.example.com"),
		endpoint.NewEndpoint("txt.example.com", "TXT", `"heritage=external-dns"`),
		endpoint.NewEndpoint("gone.example.com", "A", "1.2.3.4"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	assertEqual(t, f.mutations(), []string{"remove 3", "remove 6", "remove 5"})
	// one listing per touched zone
	assertEqual(t, f.calls[:1], []string{"list example.com"})
}

func TestApplyTypeChange(t *testing.T) {
	f := newFake()
	p := New(f, nil, 300, false)
	err := p.ApplyChanges(context.Background(), &plan.Changes{
		Create: []*endpoint.Endpoint{endpoint.NewEndpoint("www.example.com", "CNAME", "lb.example.com")},
		Delete: []*endpoint.Endpoint{endpoint.NewEndpoint("www.example.com", "A", "1.1.1.1", "2.2.2.2")},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertEqual(t, f.mutations(), []string{"remove 2", "remove 3", "add new1 www CNAME lb.example.com ttl=300"})
}

func TestApplyRespectsDomainFilter(t *testing.T) {
	f := newFake()
	p := New(f, endpoint.NewDomainFilterWithExclusions([]string{"example.com"}, []string{"sub.example.com"}), 300, false)
	err := p.ApplyChanges(context.Background(), &plan.Changes{Create: []*endpoint.Endpoint{
		endpoint.NewEndpoint("a.other.org", "A", "4.4.4.4"),
		endpoint.NewEndpoint("b.example.com", "A", "4.4.4.4"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	assertEqual(t, f.mutations(), []string{"add new1 b A 4.4.4.4 ttl=300"})
}

func TestApplyDryRun(t *testing.T) {
	f := newFake()
	p := New(f, nil, 300, true)
	err := p.ApplyChanges(context.Background(), &plan.Changes{
		Create:    []*endpoint.Endpoint{endpoint.NewEndpoint("new.example.com", "A", "4.4.4.4")},
		UpdateNew: []*endpoint.Endpoint{endpoint.NewEndpoint("www.example.com", "A", "7.7.7.7")},
		Delete:    []*endpoint.Endpoint{endpoint.NewEndpoint("example.com", "A", "1.1.1.1")},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertEqual(t, f.mutations(), nil)
}

func TestApplyReportsErrorsAndContinues(t *testing.T) {
	f := newFake()
	f.failAdd = true
	p := New(f, nil, 300, false)
	err := p.ApplyChanges(context.Background(), &plan.Changes{
		Create: []*endpoint.Endpoint{endpoint.NewEndpoint("new.example.com", "A", "4.4.4.4")},
		Delete: []*endpoint.Endpoint{endpoint.NewEndpoint("example.com", "A", "1.1.1.1")},
	})
	if err == nil {
		t.Fatal("expected error")
	}
	assertEqual(t, f.mutations(), []string{"remove 1"})
}

func TestAdjustEndpoints(t *testing.T) {
	p := New(newFake(), nil, 200, false)
	if p.defaultTTL != 300 {
		t.Errorf("defaultTTL = %d", p.defaultTTL)
	}
	eps, _ := p.AdjustEndpoints([]*endpoint.Endpoint{
		endpoint.NewEndpointWithTTL("a.example.com", "A", 1, "1.1.1.1"),
		endpoint.NewEndpointWithTTL("b.example.com", "A", 301, "1.1.1.1"),
		endpoint.NewEndpointWithTTL("c.example.com", "A", 999999, "1.1.1.1"),
		endpoint.NewEndpoint("d.example.com", "A", "1.1.1.1"),
	})
	var got []string
	for _, ep := range eps {
		got = append(got, fmt.Sprint(ep.RecordTTL))
	}
	assertEqual(t, got, []string{"60", "900", "86400", "0"})
}

func TestApplySRV(t *testing.T) {
	f := newFake()
	p := New(f, nil, 300, false)
	ctx := context.Background()
	// unchanged target: nothing to do
	same := endpoint.NewEndpoint("_sip._tcp.example.com", "SRV", "10 5 5060 sip.example.com.")
	if err := p.ApplyChanges(ctx, &plan.Changes{UpdateNew: []*endpoint.Endpoint{same}}); err != nil {
		t.Fatal(err)
	}
	assertEqual(t, f.mutations(), nil)

	// changed port is edited in place, then the record is deleted
	changed := endpoint.NewEndpoint("_sip._tcp.example.com", "SRV", "10 5 5061 sip.example.com.")
	if err := p.ApplyChanges(ctx, &plan.Changes{UpdateNew: []*endpoint.Endpoint{changed}}); err != nil {
		t.Fatal(err)
	}
	if err := p.ApplyChanges(ctx, &plan.Changes{Delete: []*endpoint.Endpoint{changed}}); err != nil {
		t.Fatal(err)
	}
	assertEqual(t, f.mutations(), []string{
		"edit 8 _sip._tcp SRV sip.example.com ttl=300 prio=10 weight=5 port=5061",
		"remove 8",
	})

	bad := endpoint.NewEndpoint("_x._tcp.example.com", "SRV", "10 5 sip.example.com.")
	if err := p.ApplyChanges(ctx, &plan.Changes{Create: []*endpoint.Endpoint{bad}}); err == nil {
		t.Error("expected error for malformed SRV target")
	}
}
