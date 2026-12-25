package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// followFile lee las últimas líneas de un archivo y sigue las nuevas, incluso si rota.
func followFile(ctx context.Context, path string, tail int64, line func(s string, live bool)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	r := bufio.NewReader(f)
	if st.Size() > tail {
		f.Seek(-tail, io.SeekEnd)
		r.Reset(f)
		r.ReadString('\n') // primera línea incompleta
	}
	live, partial := false, ""
	for {
		s, err := r.ReadString('\n')
		partial += s
		if err == nil {
			line(strings.TrimRight(partial, "\r\n"), live)
			partial = ""
			continue
		}
		if !errors.Is(err, io.EOF) {
			return err
		}
		live = true
		if len(partial) > 1<<20 {
			partial = ""
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
		cur, err := os.Stat(path)
		if err != nil {
			continue // en plena rotación
		}
		pos, _ := f.Seek(0, io.SeekCurrent)
		old, _ := f.Stat()
		if !os.SameFile(old, cur) || cur.Size() < pos {
			nf, err := os.Open(path)
			if err != nil {
				continue
			}
			f.Close()
			f, partial = nf, ""
			r.Reset(f)
		}
	}
}

var (
	reCrit = regexp.MustCompile(`(?i)\b(crit|critical|fatal|emerg|panic)\b`)
	reErr  = regexp.MustCompile(`(?i)\b(err|error|exception)\b`)
	reWarn = regexp.MustCompile(`(?i)\b(warn|warning)\b`)
)

func guessLevel(s string) string {
	switch {
	case reCrit.MatchString(s):
		return "critical"
	case reErr.MatchString(s):
		return "error"
	case reWarn.MatchString(s):
		return "warning"
	}
	return "info"
}

// tailFile sigue un archivo extra configurado en log_files.
func tailFile(ctx context.Context, e *Engine, path string) {
	for ctx.Err() == nil {
		err := followFile(ctx, path, 32<<10, func(s string, live bool) {
			if strings.TrimSpace(s) != "" {
				e.addLog(LogEntry{Kind: KindSystem, Level: guessLevel(s), Source: filepath.Base(path), Message: s}, live)
			}
		})
		if err != nil {
			e.warn("No se puede leer " + path + ": " + err.Error())
		}
		select {
		case <-ctx.Done():
		case <-time.After(30 * time.Second):
		}
	}
}

var reSyslog = regexp.MustCompile(`^(\d{4}-\d\d-\d\dT\S+|[A-Z][a-z]{2}\s+\d+ \d\d:\d\d:\d\d) \S+ ([^\s\[:]+)(?:\[(\d+)\])?: (.*)$`)

// parseSyslog entiende el formato clásico y el ISO 8601 de rsyslog.
func parseSyslog(s string) (t int64, ident, pid, msg string, ok bool) {
	m := reSyslog.FindStringSubmatch(s)
	if m == nil {
		return
	}
	ts, err := time.Parse(time.RFC3339Nano, m[1])
	if err != nil {
		now := time.Now()
		if ts, err = time.ParseInLocation("Jan _2 15:04:05", m[1], time.Local); err != nil {
			return
		}
		ts = time.Date(now.Year(), ts.Month(), ts.Day(), ts.Hour(), ts.Minute(), ts.Second(), 0, time.Local)
		if ts.After(now.Add(24 * time.Hour)) { // línea de diciembre leída en enero
			ts = ts.AddDate(-1, 0, 0)
		}
	}
	return ts.UnixMilli(), m[2], m[3], m[4], true
}
