package simplefin

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDecodeSetupToken(t *testing.T) {
	tok := base64.StdEncoding.EncodeToString([]byte("https://bridge.example/simplefin/claim/XYZ"))
	u, err := DecodeSetupToken("  " + tok + "\n")
	if err != nil || u != "https://bridge.example/simplefin/claim/XYZ" {
		t.Fatalf("got %q %v", u, err)
	}
	if _, err := DecodeSetupToken("not base64!!"); err == nil {
		t.Error("expected error")
	}
	if _, err := DecodeSetupToken(base64.StdEncoding.EncodeToString([]byte("hello"))); err == nil {
		t.Error("expected error for non-URL")
	}
}

func TestRedacted(t *testing.T) {
	got := Redacted("https://user:topsecret@bridge.example/simplefin")
	if strings.Contains(got, "topsecret") || !strings.Contains(got, "user") {
		t.Fatalf("Redacted = %s", got)
	}
}

func TestClaimAndAccounts(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/claim/1" && r.Method == http.MethodPost:
			_, _ = w.Write([]byte("http://u:p@" + r.Host + "/sf"))
		case r.URL.Path == "/claim/used":
			w.WriteHeader(http.StatusForbidden)
		case r.URL.Path == "/sf/accounts":
			if u, p, _ := r.BasicAuth(); u != "u" || p != "p" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			gotQuery = r.URL.RawQuery
			_, _ = w.Write([]byte(`{"errors":["Connection to Bank may need attention"],"accounts":[{
				"org":{"domain":"bank.example","name":"Bank"},
				"id":"A1","name":"Checking","currency":"USD","balance":"100.50","available-balance":"90.00","balance-date":1767268800,
				"transactions":[
				  {"id":"T1","posted":1767182400,"amount":"-10.25","description":"Coffee","payee":"Cafe","transacted_at":1767096000},
				  {"id":"T2","posted":0,"amount":"-05.00","description":"Pending thing","pending":true},
				  {"id":"T3","posted":1767182400,"amount":12.5,"description":"Numeric amount"}
				],"extra":{"x":1}}]}`))
		}
	}))
	defer srv.Close()
	c := New()
	tok := base64.StdEncoding.EncodeToString([]byte(srv.URL + "/claim/1"))
	access, err := c.Claim(context.Background(), tok)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Claim(context.Background(), base64.StdEncoding.EncodeToString([]byte(srv.URL+"/claim/used"))); err == nil || !strings.Contains(err.Error(), "already") {
		t.Errorf("expected a claimed-token error, got %v", err)
	}
	start := time.Unix(1767000000, 0)
	resp, err := c.Accounts(context.Background(), access, Options{Start: start, Pending: true, AccountIDs: []string{"A1"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"start-date=1767000000", "pending=1", "account=A1"} {
		if !strings.Contains(gotQuery, want) {
			t.Errorf("query %q missing %s", gotQuery, want)
		}
	}
	if len(resp.Errors) != 1 || len(resp.Accounts) != 1 || len(resp.Transactions) != 3 {
		t.Fatalf("resp = %+v", resp)
	}
	a := resp.Accounts[0]
	if a.OrgName != "Bank" || a.Balance.String() != "100.5" || a.Available == nil || strings.Contains(a.Raw, "transactions") {
		t.Errorf("account = %+v", a)
	}
	t1, t2 := resp.Transactions[0], resp.Transactions[1]
	if t1.Key() != "A1/T1" || t1.Pending || t1.TransactedAt.IsZero() || t1.Amount.String() != "-10.25" {
		t.Errorf("t1 = %+v", t1)
	}
	if !t2.Pending || !t2.Posted.IsZero() || t2.Amount.String() != "-5" {
		t.Errorf("t2 = %+v", t2)
	}
	// Bad credentials surface as a clear 403 error without leaking the URL.
	_, err = c.Accounts(context.Background(), strings.Replace(access, "u:p", "u:wrong", 1), Options{})
	if err == nil || !strings.Contains(err.Error(), "403") || strings.Contains(err.Error(), "wrong") {
		t.Errorf("expected a 403 error, got %v", err)
	}
}

func TestDecodeV2Connections(t *testing.T) {
	r, err := Decode([]byte(`{"errlist":[{"code":"gen.auth","msg":"re-auth needed"}],
		"connections":[{"conn_id":"C1","name":"Credit Union","org_id":"O1","org_url":"https://cu.example"}],
		"accounts":[{"id":"A","name":"Share","conn_id":"C1","currency":"USD","balance":"1","balance-date":1,"transactions":[]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if r.Accounts[0].OrgName != "Credit Union" || r.Errors[0] != "gen.auth: re-auth needed" {
		t.Errorf("got %+v %v", r.Accounts[0], r.Errors)
	}
}
