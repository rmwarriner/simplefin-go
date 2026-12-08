package journal

import (
	"regexp"
	"strings"

	"github.com/shopspring/decimal"
)

var numRe = regexp.MustCompile(`^[+-]?(\d{1,3}(,\d{3})+|\d+)?(\.\d+)?$`)

// ParseAmount parses a PTA amount such as "-12.34 USD", "$1,234.50",
// "USD -5", or "-$3". Prices (@), costs ({}) and balance assertions (=) are
// ignored. ok is false if no number is found.
func ParseAmount(s string) (amt decimal.Decimal, commodity string, ok bool) {
	s = strings.TrimSpace(s)
	for _, sep := range []string{"=", "@", "{"} {
		if i := strings.Index(s, sep); i >= 0 {
			s = strings.TrimSpace(s[:i])
		}
	}
	if s == "" {
		return decimal.Zero, "", false
	}
	neg := false
	// Strip leading sign that may come before a commodity symbol: -$12
	if strings.HasPrefix(s, "-") || strings.HasPrefix(s, "+") {
		neg = s[0] == '-'
		s = strings.TrimSpace(s[1:])
	}
	// Quoted commodity.
	var comm string
	if strings.HasPrefix(s, `"`) {
		if j := strings.Index(s[1:], `"`); j >= 0 {
			comm = s[1 : j+1]
			s = strings.TrimSpace(s[j+2:])
		}
	}
	start := strings.IndexAny(s, "+-0123456789.")
	if start < 0 {
		return decimal.Zero, "", false
	}
	if comm == "" {
		comm = strings.TrimSpace(s[:start])
	}
	rest := s[start:]
	end := 0
	for end < len(rest) && strings.ContainsRune("+-0123456789.,", rune(rest[end])) {
		end++
	}
	num := rest[:end]
	if suffix := strings.TrimSpace(rest[end:]); suffix != "" && comm == "" {
		comm = strings.Trim(suffix, `"`)
	}
	if strings.HasPrefix(num, "-") {
		neg = !neg
		num = num[1:]
	} else if strings.HasPrefix(num, "+") {
		num = num[1:]
	}
	if !numRe.MatchString(num) || num == "" || num == "." {
		return decimal.Zero, "", false
	}
	d, err := decimal.NewFromString(strings.ReplaceAll(num, ",", ""))
	if err != nil {
		return decimal.Zero, "", false
	}
	if neg {
		d = d.Neg()
	}
	return d, comm, true
}

// FormatAmount renders an amount with at least two decimal places.
func FormatAmount(d decimal.Decimal) string {
	places := int32(2)
	if e := -d.Exponent(); e > places {
		places = e
	}
	return d.StringFixed(places)
}
