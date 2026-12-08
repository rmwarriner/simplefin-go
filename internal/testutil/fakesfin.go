// Package testutil provides a fake SimpleFIN Bridge server for tests.
package testutil

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Txn is a fake transaction.
type Txn struct {
	ID           string
	Posted       time.Time // zero = pending without posted date
	TransactedAt time.Time
	Amount       string
	Description  string
	Payee        string
	Memo         string
	Pending      bool
}

// Account is a fake account.
type Account struct {
	ID, Name, Currency, Balance string
	Org                         string
	BalanceDate                 time.Time
	Txns                        []Txn
}

// Server is a fake SimpleFIN server.
type Server struct {
	*httptest.Server
	mu       sync.Mutex
	Accounts []*Account
	Requests []*http.Request
	Errors   []string
	Claimed  bool
}

const user, pass = "demo", "secret"

// New starts a fake server.
func New() *Server {
	s := &Server{}
	mux := http.NewServeMux()
	mux.HandleFunc("/claim/", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if r.Method != http.MethodPost || s.Claimed {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		s.Claimed = true
		u := strings.Replace(s.URL, "http://", "http://"+user+":"+pass+"@", 1)
		_, _ = w.Write([]byte(u + "/simplefin"))
	})
	mux.HandleFunc("/simplefin/accounts", s.accounts)
	s.Server = httptest.NewServer(mux)
	return s
}

// SetupToken returns a valid setup token for this server.
func (s *Server) SetupToken() string {
	return base64.StdEncoding.EncodeToString([]byte(s.URL + "/claim/abc"))
}

// AccessURL returns the access URL directly (skipping claim).
func (s *Server) AccessURL() string {
	return strings.Replace(s.URL, "http://", "http://"+user+":"+pass+"@", 1) + "/simplefin"
}

// Update mutates the server state under its lock.
func (s *Server) Update(f func(s *Server)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(s)
}

// RequestCount returns how many /accounts requests were served.
func (s *Server) RequestCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.Requests)
}

// Account returns an account by ID.
func (s *Server) Account(id string) *Account {
	for _, a := range s.Accounts {
		if a.ID == id {
			return a
		}
	}
	return nil
}

func (s *Server) accounts(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Requests = append(s.Requests, r)
	u, p, ok := r.BasicAuth()
	if !ok || u != user || p != pass {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	q := r.URL.Query()
	var start, end int64
	if v := q.Get("start-date"); v != "" {
		start, _ = strconv.ParseInt(v, 10, 64)
	}
	end = 1 << 62
	if v := q.Get("end-date"); v != "" {
		end, _ = strconv.ParseInt(v, 10, 64)
	}
	pending := q.Get("pending") == "1"
	only := map[string]bool{}
	for _, id := range q["account"] {
		only[id] = true
	}
	var accts []map[string]any
	for _, a := range s.Accounts {
		if len(only) > 0 && !only[a.ID] {
			continue
		}
		var txns []map[string]any
		for _, t := range a.Txns {
			if t.Pending && !pending {
				continue
			}
			when := t.Posted
			if when.IsZero() {
				when = t.TransactedAt
			}
			if when.Unix() < start || when.Unix() >= end {
				continue
			}
			m := map[string]any{"id": t.ID, "amount": t.Amount, "description": t.Description}
			if !t.Posted.IsZero() {
				m["posted"] = t.Posted.Unix()
			} else {
				m["posted"] = 0
			}
			if !t.TransactedAt.IsZero() {
				m["transacted_at"] = t.TransactedAt.Unix()
			}
			if t.Payee != "" {
				m["payee"] = t.Payee
			}
			if t.Memo != "" {
				m["memo"] = t.Memo
			}
			if t.Pending {
				m["pending"] = true
			}
			txns = append(txns, m)
		}
		if txns == nil {
			txns = []map[string]any{}
		}
		bd := a.BalanceDate
		if bd.IsZero() {
			bd = time.Now()
		}
		cur := a.Currency
		if cur == "" {
			cur = "USD"
		}
		accts = append(accts, map[string]any{
			"org":          map[string]any{"name": a.Org, "domain": "example.com", "sfin-url": "https://example.com"},
			"id":           a.ID,
			"name":         a.Name,
			"currency":     cur,
			"balance":      a.Balance,
			"balance-date": bd.Unix(),
			"transactions": txns,
		})
	}
	errs := s.Errors
	if errs == nil {
		errs = []string{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"errors": errs, "accounts": accts})
}
