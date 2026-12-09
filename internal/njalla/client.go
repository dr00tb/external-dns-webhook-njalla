// Package njalla is a minimal client for the Njalla JSON-RPC API
// (https://njal.la/api/), covering only what is needed to manage DNS records.
package njalla

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

// DefaultEndpoint is the public Njalla API endpoint.
const DefaultEndpoint = "https://njal.la/api/1/"

// maxResponseBytes bounds how much of an API response is read.
const maxResponseBytes = 16 << 20

// Client talks to the Njalla API.
type Client struct {
	token    string
	endpoint string
	http     *http.Client
}

// Option customises a Client.
type Option func(*Client)

// WithEndpoint overrides the API endpoint (useful for tests).
func WithEndpoint(url string) Option { return func(c *Client) { c.endpoint = url } }

// WithHTTPClient overrides the HTTP client.
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.http = h } }

// NewClient returns a client authenticating with the given API token.
func NewClient(token string, opts ...Option) *Client {
	c := &Client{
		token:    token,
		endpoint: DefaultEndpoint,
		http:     &http.Client{Timeout: 30 * time.Second},
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// Domain is a domain registered in the Njalla account.
type Domain struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

// Record is a single DNS record. Njalla has no record sets: a name with
// several values is represented by several records, each with its own ID.
type Record struct {
	ID      ID     `json:"id,omitempty"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	Content string `json:"content"`
	TTL     Int    `json:"ttl"`
	Prio    *Int   `json:"prio,omitempty"`   // MX and SRV
	Weight  *Int   `json:"weight,omitempty"` // SRV
	Port    *Int   `json:"port,omitempty"`   // SRV
}

// ID is a record identifier. The API has been seen to return it both as a
// JSON string and as a JSON number, so both are accepted.
type ID string

// UnmarshalJSON implements json.Unmarshaler.
func (i *ID) UnmarshalJSON(b []byte) error {
	s, err := scalarString(b)
	*i = ID(s)
	return err
}

// Int is an integer that tolerates being encoded as a JSON string.
type Int int

// UnmarshalJSON implements json.Unmarshaler.
func (i *Int) UnmarshalJSON(b []byte) error {
	s, err := scalarString(b)
	if err != nil || s == "" {
		return err
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return fmt.Errorf("njalla: invalid integer %q", s)
	}
	*i = Int(n)
	return nil
}

func scalarString(b []byte) (string, error) {
	if len(b) > 0 && b[0] == '"' {
		var s string
		err := json.Unmarshal(b, &s)
		return s, err
	}
	if string(b) == "null" {
		return "", nil
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err != nil {
		return "", err
	}
	return n.String(), nil
}

// APIError is an error reported by the Njalla API.
type APIError struct {
	Method  string
	Code    int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("njalla: %s failed: %s (code %d)", e.Method, e.Message, e.Code)
}

type rpcRequest struct {
	Method string         `json:"method"`
	Params map[string]any `json:"params"`
}

type rpcResponse struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (c *Client) call(ctx context.Context, method string, params map[string]any, out any) error {
	if params == nil {
		params = map[string]any{}
	}
	body, err := json.Marshal(rpcRequest{Method: method, Params: params})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Njalla "+c.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("njalla: %s: %w", method, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("njalla: %s: reading response: %w", method, err)
	}

	var rpc rpcResponse
	if err := json.Unmarshal(data, &rpc); err != nil {
		return fmt.Errorf("njalla: %s: unexpected response (HTTP %d)", method, resp.StatusCode)
	}
	if rpc.Error != nil {
		return &APIError{Method: method, Code: rpc.Error.Code, Message: rpc.Error.Message}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("njalla: %s: HTTP %d", method, resp.StatusCode)
	}
	if rpc.Result == nil {
		return fmt.Errorf("njalla: %s: response has no result", method)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(rpc.Result, out); err != nil {
		return fmt.Errorf("njalla: %s: decoding result: %w", method, err)
	}
	return nil
}

// ListDomains returns all domains in the account.
func (c *Client) ListDomains(ctx context.Context) ([]Domain, error) {
	var out struct {
		Domains []Domain `json:"domains"`
	}
	err := c.call(ctx, "list-domains", nil, &out)
	return out.Domains, err
}

// ListRecords returns all DNS records of a domain.
func (c *Client) ListRecords(ctx context.Context, domain string) ([]Record, error) {
	var out struct {
		Records []Record `json:"records"`
	}
	err := c.call(ctx, "list-records", map[string]any{"domain": domain}, &out)
	return out.Records, err
}

func recordParams(domain string, r Record) map[string]any {
	p := map[string]any{
		"domain":  domain,
		"name":    r.Name,
		"type":    r.Type,
		"content": r.Content,
		"ttl":     int(r.TTL),
	}
	if r.ID != "" {
		p["id"] = string(r.ID)
	}
	for key, v := range map[string]*Int{"prio": r.Prio, "weight": r.Weight, "port": r.Port} {
		if v != nil {
			p[key] = int(*v)
		}
	}
	return p
}

// AddRecord creates a record and returns it as stored, including its ID.
func (c *Client) AddRecord(ctx context.Context, domain string, r Record) (Record, error) {
	r.ID = ""
	out := r
	err := c.call(ctx, "add-record", recordParams(domain, r), &out)
	return out, err
}

// EditRecord updates the record identified by r.ID. The type of a record
// cannot be changed.
func (c *Client) EditRecord(ctx context.Context, domain string, r Record) error {
	if r.ID == "" {
		return fmt.Errorf("njalla: edit-record: record has no id")
	}
	return c.call(ctx, "edit-record", recordParams(domain, r), nil)
}

// RemoveRecord deletes the record with the given ID.
func (c *Client) RemoveRecord(ctx context.Context, domain string, id ID) error {
	return c.call(ctx, "remove-record", map[string]any{"domain": domain, "id": string(id)}, nil)
}
