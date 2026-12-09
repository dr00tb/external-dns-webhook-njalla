package njalla

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func testServer(t *testing.T, handler func(method string, params map[string]any) string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Njalla secret" {
			t.Errorf("Authorization = %q", got)
		}
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		var req rpcRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(handler(req.Method, req.Params)))
	}))
	t.Cleanup(srv.Close)
	return NewClient("secret", WithEndpoint(srv.URL))
}

func TestListRecords(t *testing.T) {
	c := testServer(t, func(method string, params map[string]any) string {
		if method != "list-records" || params["domain"] != "example.com" {
			t.Errorf("unexpected call %s %v", method, params)
		}
		return `{"result":{"records":[
			{"id":"1337","name":"@","type":"A","content":"1.2.3.4","ttl":3600},
			{"id":1338,"name":"@","type":"MX","content":"mail.example.com","ttl":"300","prio":10}
		]}}`
	})
	recs, err := c.ListRecords(context.Background(), "example.com")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 {
		t.Fatalf("got %d records", len(recs))
	}
	if recs[0].ID != "1337" || recs[0].TTL != 3600 || recs[0].Prio != nil {
		t.Errorf("record 0 = %+v", recs[0])
	}
	if recs[1].ID != "1338" || recs[1].TTL != 300 || recs[1].Prio == nil || *recs[1].Prio != 10 {
		t.Errorf("record 1 = %+v", recs[1])
	}
}

func TestListDomains(t *testing.T) {
	c := testServer(t, func(string, map[string]any) string {
		return `{"result":{"domains":[{"name":"example.com","status":"active","expiry":"2030-01-01T00:00:00Z"}]}}`
	})
	doms, err := c.ListDomains(context.Background())
	if err != nil || len(doms) != 1 || doms[0].Name != "example.com" {
		t.Fatalf("doms=%v err=%v", doms, err)
	}
}

func TestAddEditRemove(t *testing.T) {
	var calls []string
	c := testServer(t, func(method string, params map[string]any) string {
		calls = append(calls, method)
		switch method {
		case "add-record":
			if params["name"] != "www" || params["ttl"] != float64(300) || params["content"] != "1.2.3.4" {
				t.Errorf("add params = %v", params)
			}
			if _, ok := params["id"]; ok {
				t.Errorf("add-record must not send an id")
			}
			return `{"result":{"id":"42","name":"www","type":"A","content":"1.2.3.4","ttl":300}}`
		case "edit-record":
			if params["id"] != "42" || params["content"] != "5.6.7.8" {
				t.Errorf("edit params = %v", params)
			}
		case "remove-record":
			if params["id"] != "42" || params["domain"] != "example.com" {
				t.Errorf("remove params = %v", params)
			}
		}
		return `{"result":{}}`
	})
	ctx := context.Background()
	rec, err := c.AddRecord(ctx, "example.com", Record{Name: "www", Type: "A", Content: "1.2.3.4", TTL: 300})
	if err != nil || rec.ID != "42" {
		t.Fatalf("rec=%+v err=%v", rec, err)
	}
	rec.Content = "5.6.7.8"
	if err := c.EditRecord(ctx, "example.com", rec); err != nil {
		t.Fatal(err)
	}
	if err := c.RemoveRecord(ctx, "example.com", rec.ID); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 3 {
		t.Errorf("calls = %v", calls)
	}
}

func TestAPIError(t *testing.T) {
	c := testServer(t, func(string, map[string]any) string {
		return `{"error":{"code":403,"message":"Permission denied"}}`
	})
	_, err := c.ListDomains(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != 403 || apiErr.Message != "Permission denied" {
		t.Fatalf("err = %v", err)
	}
}

func TestGarbageResponse(t *testing.T) {
	c := testServer(t, func(string, map[string]any) string { return `<html>nope</html>` })
	if _, err := c.ListDomains(context.Background()); err == nil {
		t.Fatal("expected error")
	}
}

func TestAddSRVRecord(t *testing.T) {
	c := testServer(t, func(_ string, params map[string]any) string {
		if params["prio"] != float64(10) || params["weight"] != float64(0) || params["port"] != float64(5060) {
			t.Errorf("params = %v", params)
		}
		return `{"result":{"id":"9","name":"_sip._tcp","type":"SRV","content":"sip.example.com","ttl":300,"prio":10,"weight":0,"port":5060}}`
	})
	rec, err := c.AddRecord(context.Background(), "example.com", Record{
		Name: "_sip._tcp", Type: "SRV", Content: "sip.example.com", TTL: 300,
		Prio: new(Int(10)), Weight: new(Int(0)), Port: new(Int(5060)),
	})
	if err != nil || rec.ID != "9" || rec.Port == nil || *rec.Port != 5060 {
		t.Fatalf("rec=%+v err=%v", rec, err)
	}
}
