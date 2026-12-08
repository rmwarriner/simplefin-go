// Package journal reads Beancount, hledger and Ledger journals (following
// includes) far enough to find account directives with simplefin-* metadata,
// transactions already imported from SimpleFIN, and hand-entered entries for
// fuzzy matching. It also patches journals in place (see patch.go).
//
// The parser is deliberately line-oriented and lenient: it never rejects a
// journal, it only skips what it does not understand.
package journal

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/rmwarriner/simplefin-go/internal/logx"
)

// Format is a PTA dialect.
type Format string

const (
	Beancount Format = "beancount"
	HLedger   Format = "hledger"
	Ledger    Format = "ledger"
)

// ParseFormat validates a format name.
func ParseFormat(s string) (Format, error) {
	switch strings.ToLower(s) {
	case "beancount", "bean":
		return Beancount, nil
	case "hledger":
		return HLedger, nil
	case "ledger", "ledger-cli":
		return Ledger, nil
	}
	return "", fmt.Errorf("unknown PTA format %q (want beancount, hledger or ledger)", s)
}

// GuessFormat infers a format from a file extension.
func GuessFormat(path string) (Format, bool) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".beancount", ".bean":
		return Beancount, true
	case ".hledger", ".journal", ".j":
		return HLedger, true
	case ".ledger", ".dat":
		return Ledger, true
	}
	return "", false
}

// Metadata keys used on account directives and postings.
const (
	KeyID         = "simplefin-id"
	KeyPending    = "simplefin-pending"
	KeyDate       = "simplefin-date"
	KeyContra     = "simplefin-contra"
	KeyBalance    = "simplefin-balance"
	KeyPayee      = "simplefin-payee"
	KeyPayeeClean = "simplefin-payee-clean"
	KeyStart      = "simplefin-start"
	KeyTxn        = "simplefin-txn"
)

// AccountKeys are the settable simplefin-* account metadata keys.
var AccountKeys = []string{KeyID, KeyPending, KeyDate, KeyContra, KeyBalance, KeyPayee, KeyPayeeClean, KeyStart}

// Directive is an account declaration (beancount `open`, hledger/ledger `account`).
type Directive struct {
	Account   string
	File      string
	Line      int // 0-based line of the directive
	EndLine   int // last line belonging to it (metadata/comments)
	OpenDate  time.Time
	Meta      map[string]string
	MetaLines map[string]int // key -> line holding it
	Closed    bool
}

// Posting is one leg of a transaction.
type Posting struct {
	Account   string
	Amount    *decimal.Decimal // nil when elided
	Commodity string
	Line      int
	EndLine   int
	Indent    string
	AmtStart  int // byte offsets of the amount text in the line (-1 if none)
	AmtEnd    int
	Meta      map[string]string
	MetaLines map[string]int
	Assertion bool // has a balance assertion
}

// Entry is a transaction.
type Entry struct {
	File      string
	Line      int
	EndLine   int
	Date      time.Time
	DateText  string
	Flag      string // "*", "!" or "" (no flag; hledger/Ledger only)
	FlagCol   int    // byte offset of the flag in the header (-1 if none)
	FlagAt    int    // where a flag goes when Flag is "" (-1 if unknown)
	Code      string // hledger/Ledger (code), e.g. a check number
	Payee     string
	Narration string
	Postings  []*Posting
	Meta      map[string]string
	MetaLines map[string]int
}

// Pending reports whether the entry is pending: flagged ! or not flagged at
// all. (Beancount entries always have a flag; its txn keyword means *.)
func (e *Entry) Pending() bool { return e.Flag == "!" || e.Flag == "" }

// IDs returns all simplefin-txn values on the entry and its postings.
func (e *Entry) IDs() []string {
	var out []string
	if v := e.Meta[KeyTxn]; v != "" {
		out = append(out, v)
	}
	for _, p := range e.Postings {
		if v := p.Meta[KeyTxn]; v != "" {
			out = append(out, v)
		}
	}
	return out
}

// PostingFor returns the first posting to account.
func (e *Entry) PostingFor(account string) *Posting {
	for _, p := range e.Postings {
		if p.Account == account {
			return p
		}
	}
	return nil
}

// AmountOf returns the posting's amount, inferring an elided amount from
// the other postings when they share one commodity.
func (e *Entry) AmountOf(p *Posting) (decimal.Decimal, bool) {
	if p.Amount != nil {
		return *p.Amount, true
	}
	sum := decimal.Zero
	comm := ""
	for _, o := range e.Postings {
		if o == p {
			continue
		}
		if o.Amount == nil {
			return decimal.Zero, false
		}
		if comm != "" && o.Commodity != comm {
			return decimal.Zero, false
		}
		comm = o.Commodity
		sum = sum.Add(*o.Amount)
	}
	return sum.Neg(), true
}

// Ref is where a SimpleFIN transaction ID lives in the journal.
type Ref struct {
	Entry   *Entry
	Posting *Posting // nil when the ID is entry-level
}

// Journal is a parsed journal tree.
type Journal struct {
	Format     Format
	Root       string
	Files      []string
	Lines      map[string][]string
	TrailingNL map[string]bool
	Accounts   map[string]*Directive
	Entries    []*Entry
	IDs        map[string]Ref
	// Assertions records existing balance assertions as "account|YYYY-MM-DD".
	Assertions map[string]bool
}

// Load parses the journal rooted at root.
func Load(format Format, root string) (*Journal, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	j := &Journal{
		Format:     format,
		Root:       abs,
		Lines:      map[string][]string{},
		TrailingNL: map[string]bool{},
		Accounts:   map[string]*Directive{},
		IDs:        map[string]Ref{},
		Assertions: map[string]bool{},
	}
	slog.Debug("reading journal", "format", format, "root", abs)
	if err := j.loadFile(abs, 0); err != nil {
		return nil, err
	}
	for _, e := range j.Entries {
		if v := e.Meta[KeyTxn]; v != "" {
			j.IDs[v] = Ref{Entry: e}
		}
		for _, p := range e.Postings {
			if v := p.Meta[KeyTxn]; v != "" {
				j.IDs[v] = Ref{Entry: e, Posting: p}
			}
			if p.Assertion {
				j.Assertions[p.Account+"|"+e.Date.Format("2006-01-02")] = true
			}
		}
	}
	slog.Info("journal loaded", "files", len(j.Files), "entries", len(j.Entries), "accounts", len(j.Accounts), "simplefin_ids", len(j.IDs))
	return j, nil
}

// Empty returns a journal with no content, used when the root file does
// not exist yet.
func Empty(format Format, root string) *Journal {
	abs, _ := filepath.Abs(root)
	return &Journal{Format: format, Root: abs, Files: []string{abs},
		Lines: map[string][]string{abs: nil}, TrailingNL: map[string]bool{abs: true},
		Accounts: map[string]*Directive{}, IDs: map[string]Ref{}, Assertions: map[string]bool{}}
}

func (j *Journal) loadFile(path string, depth int) error {
	if depth > 32 {
		return fmt.Errorf("include depth exceeded at %s", path)
	}
	if _, seen := j.Lines[path]; seen {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	text := strings.ReplaceAll(string(b), "\r\n", "\n")
	j.TrailingNL[path] = strings.HasSuffix(text, "\n")
	text = strings.TrimSuffix(text, "\n")
	var lines []string
	if text != "" || len(b) > 0 {
		lines = strings.Split(text, "\n")
	}
	j.Lines[path] = lines
	j.Files = append(j.Files, path)
	p := &parser{j: j, file: path, lines: lines}
	before, beforeAccts := len(j.Entries), len(j.Accounts)
	includes := p.parse()
	slog.Debug("parsed file", "path", path, "lines", len(lines), "entries", len(j.Entries)-before, "accounts", len(j.Accounts)-beforeAccts, "includes", len(includes))
	for _, inc := range includes {
		pattern := inc
		if !filepath.IsAbs(pattern) {
			pattern = filepath.Join(filepath.Dir(path), pattern)
		}
		pattern = expandHome(pattern)
		matches, err := globAll(pattern)
		if err != nil {
			return fmt.Errorf("%s: include %q: %w", path, inc, err)
		}
		if len(matches) == 0 {
			if !strings.ContainsAny(pattern, "*?[") {
				return fmt.Errorf("%s: included file %q not found", path, inc)
			}
			continue
		}
		logx.Trace("include", "from", path, "pattern", inc, "matches", len(matches))
		for _, m := range matches {
			if err := j.loadFile(m, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, p[2:])
		}
	}
	return p
}

// globAll supports ** (any depth) in addition to filepath.Glob syntax.
func globAll(pattern string) ([]string, error) {
	if !strings.Contains(pattern, "**") {
		m, err := filepath.Glob(pattern)
		sort.Strings(m)
		return m, err
	}
	base := pattern[:strings.Index(pattern, "**")]
	base = filepath.Dir(base + "x")
	rest := strings.TrimPrefix(pattern[strings.Index(pattern, "**")+2:], string(filepath.Separator))
	var out []string
	err := filepath.WalkDir(base, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		ok, _ := filepath.Match(rest, filepath.Base(p))
		if rest == "" || ok {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}

// ---------------------------------------------------------------------------

var (
	dateRe       = regexp.MustCompile(`^(\d{4})[-/.](\d{1,2})[-/.](\d{1,2})`)
	beanKeyRe    = regexp.MustCompile(`^([a-z][a-zA-Z0-9_-]*):\s*(.*)$`)
	beanAcctRe   = regexp.MustCompile(`^[A-Z][A-Za-z0-9-]*(?::[A-Z0-9][A-Za-z0-9-]*)+`)
	beanStringRe = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`)
	hlTagRe      = regexp.MustCompile(`(?:^|[\s,])([^\s,:;]+):[ \t]*([^,]*)`)
	ledgerTagRe  = regexp.MustCompile(`^\s*;+\s*([^\s:;]+):\s+(.*?)\s*$`)
	twoSpaceRe   = regexp.MustCompile(`  |\t`)
)

type parser struct {
	j     *Journal
	file  string
	lines []string
	i     int
}

func isIndented(s string) bool { return s != "" && (s[0] == ' ' || s[0] == '\t') }
func isBlank(s string) bool    { return strings.TrimSpace(s) == "" }

func leadingWS(s string) string { return s[:len(s)-len(strings.TrimLeft(s, " \t"))] }

func parseDate(s string) (time.Time, string, bool) {
	m := dateRe.FindStringSubmatch(s)
	if m == nil {
		return time.Time{}, "", false
	}
	t, err := time.Parse("2006-1-2", m[1]+"-"+m[2]+"-"+m[3])
	if err != nil {
		return time.Time{}, "", false
	}
	return t, m[0], true
}

func (p *parser) parse() []string {
	var includes []string
	for p.i = 0; p.i < len(p.lines); {
		line := p.lines[p.i]
		trimmed := strings.TrimSpace(line)
		switch {
		case isBlank(line) || isIndented(line):
			p.i++
		case p.j.Format != Beancount && (trimmed == "comment" || trimmed == "test"):
			p.i++
			for p.i < len(p.lines) && strings.TrimSpace(p.lines[p.i]) != "end comment" && strings.TrimSpace(p.lines[p.i]) != "end test" {
				p.i++
			}
			p.i++
		case strings.HasPrefix(line, "include ") || strings.HasPrefix(line, "!include "):
			arg := strings.TrimSpace(line[strings.Index(line, " ")+1:])
			if i := strings.Index(arg, "  ;"); i >= 0 && p.j.Format != Beancount {
				arg = strings.TrimSpace(arg[:i])
			}
			if p.j.Format == Beancount {
				if m := beanStringRe.FindStringSubmatch(arg); m != nil {
					arg = m[1]
				}
			} else if strings.Contains(arg, ":") && !filepath.IsAbs(arg) && len(arg) > 2 && arg[1] != ':' {
				// hledger: "include FORMAT:path"
				if k := strings.Index(arg, ":"); k > 0 && k < 12 {
					arg = arg[k+1:]
				}
			}
			includes = append(includes, strings.Trim(arg, `"`))
			p.i++
		case p.j.Format != Beancount && strings.HasPrefix(line, "account "):
			p.parseAccountDirective()
		case dateRe.MatchString(line):
			p.parseDated()
		default:
			p.i++
		}
	}
	return includes
}

// block returns the index just past the indented block following line i.
func (p *parser) blockEnd(i int) int {
	k := i + 1
	for k < len(p.lines) && isIndented(p.lines[k]) && !isBlank(p.lines[k]) {
		k++
	}
	return k
}

func (p *parser) parseAccountDirective() {
	line := p.lines[p.i]
	rest := strings.TrimSpace(line[len("account "):])
	name := rest
	comment := ""
	if loc := regexp.MustCompile(`(  |\t|^);`).FindStringIndex(rest); loc != nil {
		name = strings.TrimSpace(rest[:loc[0]])
		comment = rest[loc[1]:]
	} else if p.j.Format == Ledger {
		if k := strings.Index(rest, ";"); k >= 0 {
			name, comment = strings.TrimSpace(rest[:k]), rest[k+1:]
		}
	}
	name = strings.TrimSpace(twoSpaceRe.Split(name, 2)[0])
	d := &Directive{Account: name, File: p.file, Line: p.i, Meta: map[string]string{}, MetaLines: map[string]int{}}
	p.addTags(d.Meta, d.MetaLines, comment, p.i, true)
	end := p.blockEnd(p.i)
	for k := p.i + 1; k < end; k++ {
		t := strings.TrimSpace(p.lines[k])
		if strings.HasPrefix(t, ";") || strings.HasPrefix(t, "#") {
			p.addTags(d.Meta, d.MetaLines, strings.TrimLeft(t, ";# "), k, false)
		}
	}
	d.EndLine = end - 1
	p.j.addDirective(d)
	p.i = end
}

// addTags extracts key: value metadata from a comment.
func (p *parser) addTags(meta map[string]string, lines map[string]int, comment string, line int, inline bool) {
	if p.j.Format == Ledger {
		if m := ledgerTagRe.FindStringSubmatch(";" + comment); m != nil {
			meta[m[1]] = m[2]
			lines[m[1]] = line
		}
		return
	}
	for _, m := range hlTagRe.FindAllStringSubmatch(comment, -1) {
		meta[m[1]] = strings.TrimSpace(m[2])
		lines[m[1]] = line
	}
}

func (j *Journal) addDirective(d *Directive) {
	if old, ok := j.Accounts[d.Account]; ok {
		// Merge repeated declarations; keep the first location for patching.
		for k, v := range d.Meta {
			if _, exists := old.Meta[k]; !exists {
				old.Meta[k] = v
			}
		}
		if d.Closed {
			old.Closed = true
		}
		return
	}
	j.Accounts[d.Account] = d
}

func (p *parser) parseDated() {
	line := p.lines[p.i]
	date, dateText, _ := parseDate(line)
	rest := line[len(dateText):]
	if p.j.Format == Beancount {
		p.parseBeancountDated(date, dateText, rest)
		return
	}
	p.parseLedgerTxn(date, dateText, rest)
}

// --- Beancount --------------------------------------------------------------

func (p *parser) parseBeancountDated(date time.Time, dateText, rest string) {
	fields := strings.Fields(rest)
	end := p.blockEnd(p.i)
	if len(fields) == 0 {
		p.i = end
		return
	}
	kw := fields[0]
	switch kw {
	case "open", "close":
		if len(fields) < 2 {
			break
		}
		acct := fields[1]
		if kw == "close" {
			if d, ok := p.j.Accounts[acct]; ok {
				d.Closed = true
			}
			break
		}
		d := &Directive{Account: acct, File: p.file, Line: p.i, EndLine: end - 1, OpenDate: date, Meta: map[string]string{}, MetaLines: map[string]int{}}
		for k := p.i + 1; k < end; k++ {
			if m := beanKeyRe.FindStringSubmatch(strings.TrimSpace(p.lines[k])); m != nil {
				d.Meta[m[1]] = beanValue(m[2])
				d.MetaLines[m[1]] = k
			}
		}
		p.j.addDirective(d)
	case "balance":
		if len(fields) >= 2 {
			p.j.Assertions[fields[1]+"|"+date.AddDate(0, 0, -1).Format("2006-01-02")] = true
		}
	case "txn", "*", "!", "&", "#", "?", "%", "P", "S", "T", "C", "U", "R", "M":
		if kw == "P" && len(fields) > 1 && !strings.HasPrefix(fields[1], `"`) {
			break // price directive
		}
		p.parseBeancountTxn(date, dateText, rest, end)
	}
	p.i = end
}

func beanValue(v string) string {
	v = strings.TrimSpace(v)
	if m := beanStringRe.FindStringSubmatch(v); m != nil && strings.HasPrefix(v, `"`) {
		return strings.ReplaceAll(m[1], `\"`, `"`)
	}
	switch v {
	case "TRUE":
		return "true"
	case "FALSE":
		return "false"
	}
	return v
}

func (p *parser) parseBeancountTxn(date time.Time, dateText, rest string, end int) {
	e := &Entry{File: p.file, Line: p.i, EndLine: end - 1, Date: date, DateText: dateText, FlagCol: -1, FlagAt: -1,
		Meta: map[string]string{}, MetaLines: map[string]int{}}
	header := p.lines[p.i]
	trimmed := strings.TrimLeft(rest, " \t")
	off := len(header) - len(trimmed)
	if strings.HasPrefix(trimmed, "txn") {
		e.Flag = "*"
	} else {
		e.Flag = trimmed[:1]
		e.FlagCol = off
	}
	strs := beanStringRe.FindAllStringSubmatch(header[strings.Index(header, trimmed):], -1)
	switch {
	case len(strs) >= 2:
		e.Payee, e.Narration = strs[0][1], strs[1][1]
	case len(strs) == 1:
		e.Narration = strs[0][1]
	}
	var cur *Posting
	for k := p.i + 1; k < end; k++ {
		raw := p.lines[k]
		t := strings.TrimSpace(raw)
		if strings.HasPrefix(t, ";") {
			continue
		}
		if m := beanKeyRe.FindStringSubmatch(t); m != nil {
			if cur != nil && len(leadingWS(raw)) > len(cur.Indent) {
				cur.Meta[m[1]] = beanValue(m[2])
				cur.MetaLines[m[1]] = k
				cur.EndLine = k
			} else if cur == nil {
				e.Meta[m[1]] = beanValue(m[2])
				e.MetaLines[m[1]] = k
			}
			continue
		}
		body := t
		if len(body) > 2 && strings.ContainsRune("*!", rune(body[0])) && body[1] == ' ' {
			body = strings.TrimSpace(body[2:])
		}
		acct := beanAcctRe.FindString(body)
		if acct == "" {
			continue
		}
		cur = &Posting{Account: acct, Line: k, EndLine: k, Indent: leadingWS(raw), AmtStart: -1, AmtEnd: -1,
			Meta: map[string]string{}, MetaLines: map[string]int{}}
		after := body[len(acct):]
		if c := strings.Index(after, ";"); c >= 0 {
			after = after[:c]
		}
		if a, comm, ok := ParseAmount(after); ok {
			cur.Amount, cur.Commodity = &a, comm
			numText := strings.TrimSpace(after)
			for _, sep := range []string{"@", "{"} {
				if i := strings.Index(numText, sep); i >= 0 {
					numText = strings.TrimSpace(numText[:i])
				}
			}
			if s := strings.Index(raw, numText); s >= 0 {
				cur.AmtStart, cur.AmtEnd = s, s+len(numText)
			}
		}
		e.Postings = append(e.Postings, cur)
	}
	p.j.Entries = append(p.j.Entries, e)
}

// --- hledger / Ledger -------------------------------------------------------

var codeRe = regexp.MustCompile(`^\(([^)]*)\)\s*`)

func (p *parser) parseLedgerTxn(date time.Time, dateText, rest string) {
	end := p.blockEnd(p.i)
	header := p.lines[p.i]
	e := &Entry{File: p.file, Line: p.i, EndLine: end - 1, Date: date, DateText: dateText, FlagCol: -1, FlagAt: -1,
		Meta: map[string]string{}, MetaLines: map[string]int{}}
	// Secondary date: =DATE
	if strings.HasPrefix(rest, "=") {
		k := strings.IndexAny(rest, " \t")
		if k < 0 {
			k = len(rest)
		}
		rest = rest[k:]
	}
	trimmed := strings.TrimLeft(rest, " \t")
	off := len(header) - len(trimmed)
	if trimmed != "" && (trimmed[0] == '*' || trimmed[0] == '!') {
		e.Flag = trimmed[:1]
		e.FlagCol = off
		trimmed = strings.TrimLeft(trimmed[1:], " \t")
	} else {
		e.FlagAt = off // before the code/description
	}
	if m := codeRe.FindStringSubmatch(trimmed); m != nil {
		e.Code = strings.TrimSpace(m[1])
		trimmed = trimmed[len(m[0]):]
	}
	desc, comment := splitComment(trimmed, p.j.Format)
	if p.j.Format == HLedger {
		if k := strings.Index(desc, "|"); k >= 0 {
			e.Payee, e.Narration = strings.TrimSpace(desc[:k]), strings.TrimSpace(desc[k+1:])
		} else {
			e.Payee = strings.TrimSpace(desc)
		}
	} else {
		e.Payee = strings.TrimSpace(desc)
	}
	p.addTags(e.Meta, e.MetaLines, comment, p.i, true)
	var cur *Posting
	for k := p.i + 1; k < end; k++ {
		raw := p.lines[k]
		t := strings.TrimSpace(raw)
		if strings.HasPrefix(t, ";") || strings.HasPrefix(t, "#") {
			c := strings.TrimLeft(t, ";# ")
			if cur != nil {
				p.addTags(cur.Meta, cur.MetaLines, c, k, false)
				cur.EndLine = k
			} else {
				p.addTags(e.Meta, e.MetaLines, c, k, false)
			}
			continue
		}
		body := t
		if len(body) > 1 && (body[0] == '*' || body[0] == '!') {
			body = strings.TrimLeft(body[1:], " \t")
		}
		body, comment := splitComment(body, p.j.Format)
		parts := twoSpaceRe.Split(body, 2)
		acct := strings.TrimSpace(parts[0])
		acct = strings.Trim(acct, "()[]")
		if acct == "" {
			continue
		}
		cur = &Posting{Account: acct, Line: k, EndLine: k, Indent: leadingWS(raw), AmtStart: -1, AmtEnd: -1,
			Meta: map[string]string{}, MetaLines: map[string]int{}}
		if len(parts) == 2 {
			amtText := strings.TrimSpace(parts[1])
			if strings.Contains(amtText, "=") {
				cur.Assertion = true
			}
			if a, comm, ok := ParseAmount(amtText); ok {
				cur.Amount, cur.Commodity = &a, comm
				numText := amtText
				for _, sep := range []string{"=", "@", "{"} {
					if i := strings.Index(numText, sep); i >= 0 {
						numText = strings.TrimSpace(numText[:i])
					}
				}
				if s := strings.Index(raw, numText); s >= 0 {
					cur.AmtStart, cur.AmtEnd = s, s+len(numText)
				}
			}
		}
		p.addTags(cur.Meta, cur.MetaLines, comment, k, true)
		e.Postings = append(e.Postings, cur)
	}
	p.j.Entries = append(p.j.Entries, e)
	p.i = end
}

// splitComment splits text at its trailing ; comment. In hledger and Ledger
// a semicolon in a description starts a comment.
func splitComment(s string, f Format) (string, string) {
	if k := strings.Index(s, ";"); k >= 0 {
		return strings.TrimRight(s[:k], " \t"), s[k+1:]
	}
	return s, ""
}
