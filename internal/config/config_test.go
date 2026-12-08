package config

import (
	"testing"
	"time"
)

func TestParseAutoRefresh(t *testing.T) {
	cases := []struct {
		in  string
		d   time.Duration
		on  bool
		bad bool
	}{
		{"", 4 * time.Hour, true, false},
		{"4h", 4 * time.Hour, true, false},
		{"90m", 90 * time.Minute, true, false},
		{"1h30m", 90 * time.Minute, true, false},
		{"2", 2 * time.Hour, true, false}, // bare number = hours
		{"0.5", 30 * time.Minute, true, false},
		{"off", 0, false, false},
		{"never", 0, false, false},
		{"0", 0, false, false},
		{"-1h", 0, false, true},
		{"soon", 0, false, true},
	}
	for _, c := range cases {
		d, on, err := ParseAutoRefresh(c.in)
		if (err != nil) != c.bad || d != c.d || on != c.on {
			t.Errorf("ParseAutoRefresh(%q) = %v %v %v", c.in, d, on, err)
		}
	}
}

func TestAutoRefreshSetting(t *testing.T) {
	p := &Profile{}
	if v, _ := p.Get("auto_refresh"); v != "4h" {
		t.Errorf("default = %q", v)
	}
	if err := p.Set("auto_refresh", "soon"); err == nil {
		t.Error("expected an error for an invalid duration")
	}
	if err := p.Set("auto_refresh", "1h30m"); err != nil {
		t.Fatal(err)
	}
	if v, _ := p.Get("auto_refresh"); v != "1h30m" {
		t.Errorf("got %q", v)
	}
	if err := p.Set("auto_refresh", "off"); err != nil {
		t.Fatal(err)
	}
	if _, on := p.AutoRefreshInterval(); on {
		t.Error("off should disable auto refresh")
	}
	if v, _ := p.Get("auto_refresh"); v != "off" {
		t.Errorf("got %q", v)
	}
}
