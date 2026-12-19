package catchup

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	LastName = "catchup.last"
	LogName  = "catchup.log"
	// StdoutName is where a scheduler sends the process's own output.
	StdoutName = "catchup.stdout"
	LogCap     = 1 << 20   // above this the log is cut
	LogKeep    = 200 << 10 // the tail kept when it is cut
)

// Outcome is one run of `catch-up`.
type Outcome struct {
	Time       time.Time
	Result     string // ran, skipped or error
	Detail     string // one line: what it did or why it did not run
	Duration   time.Duration
	Embedded   int
	Summarized int
	Errors     string // first line of what went wrong, "" when nothing
}

func flat(s string) string {
	return strings.TrimSpace(strings.NewReplacer("\t", " ", "\r", " ", "\n", " ").Replace(s))
}

// Line is the tab-separated record, newline terminated:
// time (RFC 3339 UTC), result, detail, seconds, embedded, summarized, errors.
func (o Outcome) Line() string {
	return strings.Join([]string{
		o.Time.UTC().Format(time.RFC3339), o.Result, flat(o.Detail),
		strconv.Itoa(int(o.Duration.Seconds())), strconv.Itoa(o.Embedded), strconv.Itoa(o.Summarized), flat(o.Errors),
	}, "\t") + "\n"
}

// ParseLine is the inverse of Line.
func ParseLine(s string) (Outcome, error) {
	f := strings.Split(strings.TrimRight(s, "\r\n"), "\t")
	if len(f) != 7 {
		return Outcome{}, fmt.Errorf("catchup record: want 7 fields, got %d", len(f))
	}
	t, err := time.Parse(time.RFC3339, f[0])
	if err != nil {
		return Outcome{}, err
	}
	sec, e1 := strconv.Atoi(f[3])
	emb, e2 := strconv.Atoi(f[4])
	sum, e3 := strconv.Atoi(f[5])
	if e1 != nil || e2 != nil || e3 != nil {
		return Outcome{}, fmt.Errorf("catchup record: bad number")
	}
	return Outcome{Time: t, Result: f[1], Detail: f[2], Duration: time.Duration(sec) * time.Second, Embedded: emb, Summarized: sum, Errors: f[6]}, nil
}

// WriteLast overwrites dir/catchup.last with the outcome.
func WriteLast(dir string, o Outcome) error {
	return os.WriteFile(filepath.Join(dir, LastName), []byte(o.Line()), 0o600)
}

// ReadLast reads dir/catchup.last.
func ReadLast(dir string) (Outcome, bool) {
	b, err := os.ReadFile(filepath.Join(dir, LastName))
	if err != nil {
		return Outcome{}, false
	}
	o, err := ParseLine(string(b))
	return o, err == nil
}

// AppendLog appends text to dir/catchup.log and cuts the file to its last
// LogKeep bytes when it is above LogCap.
func AppendLog(dir, text string) error {
	p := filepath.Join(dir, LogName)
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return CapFile(p)
}

// CapFile cuts path to its last LogKeep bytes (from a line start) when it is
// above LogCap.
func CapFile(path string) error {
	fi, err := os.Stat(path)
	if err != nil || fi.Size() <= LogCap {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	b = b[len(b)-LogKeep:]
	if i := strings.IndexByte(string(b), '\n'); i >= 0 {
		b = b[i+1:]
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
