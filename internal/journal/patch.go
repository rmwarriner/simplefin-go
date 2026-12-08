package journal

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pmezard/go-difflib/difflib"
	"github.com/shopspring/decimal"
)

// Patch accumulates edits to journal files. Line numbers always refer to
// the journal as loaded, so edits can be added in any order.
type Patch struct {
	j        *Journal
	replace  map[string]map[int]string
	insert   map[string]map[int][]string // inserted after line (-1 = top of file)
	appendTo map[string][]string
	newFiles map[string]bool
	declared map[string]bool // accounts declared by this patch
}

// NewPatch starts an empty patch.
func (j *Journal) NewPatch() *Patch {
	return &Patch{j: j, replace: map[string]map[int]string{}, insert: map[string]map[int][]string{},
		appendTo: map[string][]string{}, newFiles: map[string]bool{}, declared: map[string]bool{}}
}

// Empty reports whether the patch changes nothing.
func (p *Patch) Empty() bool {
	return len(p.replace) == 0 && len(p.insert) == 0 && len(p.appendTo) == 0
}

func (p *Patch) line(file string, n int) string {
	if r, ok := p.replace[file][n]; ok {
		return r
	}
	return p.j.Lines[file][n]
}

// Replace replaces a line.
func (p *Patch) Replace(file string, n int, text string) {
	if p.replace[file] == nil {
		p.replace[file] = map[int]string{}
	}
	p.replace[file][n] = text
}

// InsertAfter inserts lines after line n.
func (p *Patch) InsertAfter(file string, n int, lines ...string) {
	if p.insert[file] == nil {
		p.insert[file] = map[int][]string{}
	}
	p.insert[file][n] = append(p.insert[file][n], lines...)
}

// Append adds text to the end of a file (created if missing).
func (p *Patch) Append(file string, lines ...string) {
	abs, _ := filepath.Abs(file)
	if _, ok := p.j.Lines[abs]; !ok {
		b, err := os.ReadFile(abs)
		if err == nil {
			text := strings.TrimSuffix(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
			if text != "" {
				p.j.Lines[abs] = strings.Split(text, "\n")
			} else {
				p.j.Lines[abs] = nil
			}
			p.j.TrailingNL[abs] = len(b) == 0 || strings.HasSuffix(string(b), "\n")
		} else {
			p.j.Lines[abs] = nil
			p.j.TrailingNL[abs] = true
			p.newFiles[abs] = true
		}
	}
	p.appendTo[abs] = append(p.appendTo[abs], lines...)
}

// Result renders the patched content of every changed file.
func (p *Patch) Result() map[string]string {
	files := map[string]bool{}
	for f := range p.replace {
		files[f] = true
	}
	for f := range p.insert {
		files[f] = true
	}
	for f := range p.appendTo {
		files[f] = true
	}
	out := map[string]string{}
	for f := range files {
		orig := p.j.Lines[f]
		var lines []string
		lines = append(lines, p.insert[f][-1]...)
		for i := range orig {
			if l := p.line(f, i); l != deleteMarker {
				lines = append(lines, l)
			}
			lines = append(lines, p.insert[f][i]...)
		}
		if add := p.appendTo[f]; len(add) > 0 {
			// Separate from existing content with one blank line.
			for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
				lines = lines[:len(lines)-1]
			}
			if len(lines) > 0 {
				lines = append(lines, "")
			}
			lines = append(lines, add...)
		}
		text := strings.Join(lines, "\n")
		if p.j.TrailingNL[f] || len(p.appendTo[f]) > 0 {
			text += "\n"
		}
		out[f] = text
	}
	return out
}

func (p *Patch) original(f string) string {
	if p.newFiles[f] {
		return ""
	}
	text := strings.Join(p.j.Lines[f], "\n")
	if p.j.TrailingNL[f] && len(p.j.Lines[f]) > 0 {
		text += "\n"
	}
	return text
}

// Diff returns a unified diff of the patch.
func (p *Patch) Diff() string {
	res := p.Result()
	files := make([]string, 0, len(res))
	for f := range res {
		files = append(files, f)
	}
	sort.Strings(files)
	var b strings.Builder
	for _, f := range files {
		from := f
		if p.newFiles[f] {
			from = "/dev/null"
		}
		d, _ := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
			A: difflib.SplitLines(p.original(f)), B: difflib.SplitLines(res[f]),
			FromFile: from, ToFile: f, Context: 2,
		})
		b.WriteString(d)
	}
	return b.String()
}

// ErrChanged means a file changed on disk after the journal was loaded.
var ErrChanged = errors.New("journal file changed on disk since it was read; re-run the command")

// Write applies the patch, replacing each changed file atomically. backup, if
// not nil, is called once with every file about to change (after checking
// that none changed on disk) and must save copies of them.
func (p *Patch) Write(backup func(files []string) error) ([]string, error) {
	res := p.Result()
	var written []string
	files := make([]string, 0, len(res))
	for f := range res {
		files = append(files, f)
	}
	sort.Strings(files)
	// Verify nothing changed underneath us before touching anything.
	for _, f := range files {
		if p.newFiles[f] {
			if _, err := os.Stat(f); err == nil {
				return nil, fmt.Errorf("%s: %w", f, ErrChanged)
			}
			continue
		}
		cur, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		norm := strings.ReplaceAll(string(cur), "\r\n", "\n")
		wasEmpty := len(p.j.Lines[f]) == 0 && strings.TrimSpace(norm) == ""
		if sha256.Sum256([]byte(norm)) != sha256.Sum256([]byte(p.original(f))) && !wasEmpty {
			return nil, fmt.Errorf("%s: %w", f, ErrChanged)
		}
	}
	if backup != nil {
		if err := backup(files); err != nil {
			return nil, fmt.Errorf("backup failed, nothing written: %w", err)
		}
	}
	for _, f := range files {
		mode := os.FileMode(0o644)
		if st, err := os.Stat(f); err == nil {
			mode = st.Mode().Perm()
		} else if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			return written, err
		}
		tmp := f + ".simplefin-go.tmp"
		if err := os.WriteFile(tmp, []byte(res[f]), mode); err != nil {
			return written, err
		}
		if err := os.Rename(tmp, f); err != nil {
			_ = os.Remove(tmp)
			return written, err
		}
		written = append(written, f)
		slog.Info("wrote file", "path", f)
	}
	return written, nil
}

// Changed returns the files the patch touches.
func (p *Patch) Changed() []string {
	var out []string
	for f := range p.Result() {
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}

// ---------------------------------------------------------------------------
// Metadata formatting

// MetaValue renders a metadata value in the journal's syntax.
func (j *Journal) MetaValue(key, v string) string {
	if j.Format != Beancount {
		return v
	}
	switch key {
	case KeyPending, KeyBalance:
		if b, err := strconv.ParseBool(v); err == nil {
			if b {
				return "TRUE"
			}
			return "FALSE"
		}
	case KeyStart:
		if _, err := time.Parse("2006-01-02", v); err == nil {
			return v
		}
	}
	return Quote(v)
}

// Quote renders a beancount string literal.
func Quote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}

// MetaLine renders a metadata line for a directive or posting with the
// given base indent.
func (j *Journal) MetaLine(indent, key, value string) string {
	if j.Format == Beancount {
		return indent + key + ": " + j.MetaValue(key, value)
	}
	return indent + "; " + key + ": " + value
}

// SetAccountMeta sets (or adds) simplefin-* metadata on an existing account
// directive. Empty values remove the key.
func (p *Patch) SetAccountMeta(d *Directive, kv [][2]string) {
	indent := "  "
	if p.j.Format != Beancount {
		indent = "    "
	}
	for k := d.Line + 1; k <= d.EndLine; k++ {
		if l := p.j.Lines[d.File][k]; strings.TrimSpace(l) != "" {
			indent = leadingWS(l)
			break
		}
	}
	for _, e := range kv {
		key, val := e[0], e[1]
		if cur, ok := d.Meta[key]; ok && cur == val {
			continue
		}
		if ln, ok := d.MetaLines[key]; ok {
			p.replaceMeta(d.File, ln, key, val, indent)
			continue
		}
		if val == "" {
			continue
		}
		p.InsertAfter(d.File, d.EndLine, p.j.MetaLine(indent, key, val))
	}
}

// replaceMeta rewrites key's value on line ln (deleting the line if it only
// held that key and val is empty).
func (p *Patch) replaceMeta(file string, ln int, key, val, indent string) {
	line := p.line(file, ln)
	switch p.j.Format {
	case Beancount:
		if val == "" {
			p.Replace(file, ln, deleteMarker)
			return
		}
		p.Replace(file, ln, leadingWS(line)+key+": "+p.j.MetaValue(key, val))
	case Ledger:
		if val == "" {
			p.Replace(file, ln, deleteMarker)
			return
		}
		re := regexp.MustCompile(`(` + regexp.QuoteMeta(key) + `:\s+).*$`)
		p.Replace(file, ln, re.ReplaceAllString(line, "${1}"+escapeRepl(val)))
	default:
		re := regexp.MustCompile(`(` + regexp.QuoteMeta(key) + `:[ \t]*)[^,]*`)
		if val == "" {
			re = regexp.MustCompile(`,?\s*` + regexp.QuoteMeta(key) + `:[ \t]*[^,]*`)
			nl := re.ReplaceAllString(line, "")
			if t := strings.TrimSpace(nl); t == ";" || t == "" {
				if ln > 0 && strings.HasPrefix(strings.TrimSpace(line), ";") {
					p.Replace(file, ln, deleteMarker)
					return
				}
				nl = strings.TrimRight(strings.TrimSuffix(strings.TrimRight(nl, " \t"), ";"), " \t")
			}
			p.Replace(file, ln, nl)
			return
		}
		p.Replace(file, ln, re.ReplaceAllString(line, "${1}"+escapeRepl(val)))
	}
}

func escapeRepl(s string) string { return strings.ReplaceAll(s, "$", "$$") }

// NewAccount describes an account directive to create.
type NewAccount struct {
	Account   string
	OpenDate  time.Time
	Commodity string
	Meta      [][2]string
	// Opening, when set, adds an opening-balance transaction against
	// OpeningEquity dated OpenDate.
	Opening       *decimal.Decimal
	OpeningEquity string
}

// DefaultOpeningEquity is the equity account for opening balances.
const DefaultOpeningEquity = "Equity:Opening-Balances"

func (p *Patch) openingLines(a NewAccount) []string {
	if a.Opening == nil {
		return nil
	}
	eq := a.OpeningEquity
	if eq == "" {
		eq = DefaultOpeningEquity
	}
	amt := FormatAmount(*a.Opening) + " " + a.Commodity
	if p.j.Format == Beancount {
		return []string{"", a.OpenDate.Format("2006-01-02") + ` * "Opening balance"`, "  " + a.Account + "  " + amt, "  " + eq}
	}
	date := a.OpenDate.Format("2006-01-02")
	if p.j.Format == Ledger {
		date = a.OpenDate.Format("2006/01/02")
	}
	return []string{"", date + " * Opening balance", "    " + a.Account + "  " + amt, "    " + eq}
}

// AddAccount inserts a new account directive. It goes after the last
// existing directive in the file that holds the most directives, or at the
// end of the root file.
func (p *Patch) AddAccount(a NewAccount) {
	if p.declared[a.Account] {
		return
	}
	p.declared[a.Account] = true
	var lines []string
	if p.j.Format == Beancount {
		h := a.OpenDate.Format("2006-01-02") + " open " + a.Account
		if a.Commodity != "" {
			h += " " + a.Commodity
		}
		lines = append(lines, h)
		for _, kv := range a.Meta {
			if kv[1] != "" {
				lines = append(lines, p.j.MetaLine("  ", kv[0], kv[1]))
			}
		}
	} else {
		lines = append(lines, "account "+a.Account)
		for _, kv := range a.Meta {
			if kv[1] != "" {
				lines = append(lines, p.j.MetaLine("    ", kv[0], kv[1]))
			}
		}
	}
	if opening := p.openingLines(a); opening != nil {
		eq := a.OpeningEquity
		if eq == "" {
			eq = DefaultOpeningEquity
		}
		if _, ok := p.j.Accounts[eq]; !ok && p.j.Format == Beancount && !p.declared[eq] {
			lines = append(lines, a.OpenDate.Format("2006-01-02")+" open "+eq)
			p.declared[eq] = true
		}
		lines = append(lines, opening...)
	}
	// Choose placement.
	count := map[string]int{}
	last := map[string]int{}
	for _, d := range p.j.Accounts {
		count[d.File]++
		if d.EndLine > last[d.File] || count[d.File] == 1 {
			if d.EndLine >= last[d.File] {
				last[d.File] = d.EndLine
			}
		}
	}
	best := ""
	for f, n := range count {
		if best == "" || n > count[best] || (n == count[best] && f < best) {
			best = f
		}
	}
	if best == "" {
		p.Append(p.j.Root, lines...)
		return
	}
	// Keep a blank line between blocks for multi-line directives.
	if p.j.Format == Ledger || len(lines) > 1 {
		lines = append([]string{""}, lines...)
	}
	p.InsertAfter(best, last[best], lines...)
}

// Journal returns the journal the patch applies to.
func (p *Patch) Journal() *Journal { return p.j }

// MarkPosted flips an entry's flag from ! to * and optionally updates its
// date and the amount on one posting.
func (p *Patch) MarkPosted(e *Entry, date time.Time, post *Posting, amount *decimal.Decimal) {
	p.updateEntry(e, true, date, post, amount)
}

// MarkPendingChanged updates a still-pending entry's date and amount.
func (p *Patch) MarkPendingChanged(e *Entry, date time.Time, post *Posting, amount *decimal.Decimal) {
	p.updateEntry(e, false, date, post, amount)
}

func (p *Patch) updateEntry(e *Entry, posted bool, date time.Time, post *Posting, amount *decimal.Decimal) {
	header := p.line(e.File, e.Line)
	if posted && e.FlagCol >= 0 && e.FlagCol < len(header) && header[e.FlagCol] == '!' {
		header = header[:e.FlagCol] + "*" + header[e.FlagCol+1:]
	} else if posted && e.Flag == "" && e.FlagAt >= 0 && e.FlagAt <= len(header) {
		// Unflagged entries are pending too: add the * flag.
		flag := "*"
		if e.FlagAt == 0 || (header[e.FlagAt-1] != ' ' && header[e.FlagAt-1] != '\t') {
			flag = " " + flag
		}
		if e.FlagAt < len(header) {
			flag += " "
		}
		header = header[:e.FlagAt] + flag + header[e.FlagAt:]
	}
	if !date.IsZero() && !date.Equal(e.Date) && strings.HasPrefix(header, e.DateText) {
		header = formatLike(e.DateText, date) + header[len(e.DateText):]
	}
	if header != p.j.Lines[e.File][e.Line] {
		p.Replace(e.File, e.Line, header)
	}
	if post != nil && amount != nil && post.AmtStart >= 0 {
		line := p.line(e.File, post.Line)
		old := line[post.AmtStart:post.AmtEnd]
		_, comm, _ := ParseAmount(old)
		nt := FormatAmount(*amount)
		if comm != "" && strings.HasSuffix(strings.TrimSpace(old), comm) {
			nt += " " + comm
		} else if comm != "" {
			if strings.HasPrefix(nt, "-") {
				nt = "-" + comm + nt[1:]
			} else {
				nt = comm + nt
			}
		}
		p.Replace(e.File, post.Line, line[:post.AmtStart]+nt+line[post.AmtEnd:])
	}
}

// SetPostingID sets the simplefin-txn ID on a posting, replacing any
// existing value.
func (p *Patch) SetPostingID(e *Entry, post *Posting, id string) {
	if ln, ok := post.MetaLines[KeyTxn]; ok {
		p.replaceMeta(e.File, ln, KeyTxn, id, "")
		return
	}
	if ln, ok := e.MetaLines[KeyTxn]; ok && post == nil {
		p.replaceMeta(e.File, ln, KeyTxn, id, "")
		return
	}
	p.InsertAfter(e.File, post.EndLine, p.j.MetaLine(post.Indent+"  ", KeyTxn, id))
}

func formatLike(sample string, t time.Time) string {
	sep := "-"
	if strings.Contains(sample, "/") {
		sep = "/"
	} else if strings.Contains(sample, ".") {
		sep = "."
	}
	return t.Format("2006" + sep + "01" + sep + "02")
}

// deleteMarker as a replacement drops the line.
const deleteMarker = "\x00DELETE"
