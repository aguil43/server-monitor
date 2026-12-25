package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"time"
)

// remote implementa Source contra la API de otro srvmon.
type remote struct {
	base     string
	password string
	c        *http.Client
}

func newRemote(base, password string) (*remote, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("URL no válida: %q (ejemplo: http://192.168.1.10:8765)", base)
	}
	jar, _ := cookiejar.New(nil)
	r := &remote{strings.TrimRight(base, "/"), password, &http.Client{Jar: jar}}
	return r, r.login()
}

// loginError es un rechazo del servidor, no un problema de red.
type loginError string

func (e loginError) Error() string { return "el servidor respondió: " + string(e) }

func (r *remote) login() error {
	b, _ := json.Marshal(map[string]string{"password": r.password})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", r.base+"/api/login", bytes.NewReader(b))
	res, err := r.c.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 200))
		return loginError(clean(string(msg)))
	}
	return nil
}

func (r *remote) get(path string, v any) error {
	for try := 0; ; try++ {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, "GET", r.base+path, nil)
		res, err := r.c.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode == http.StatusUnauthorized && try == 0 { // sesión caducada
			if err := r.login(); err != nil {
				return err
			}
			continue
		}
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("HTTP %d", res.StatusCode)
		}
		return json.NewDecoder(res.Body).Decode(v)
	}
}

func (r *remote) Snapshot() (v Snapshot, err error) { return v, r.get("/api/snapshot", &v) }
func (r *remote) Alerts() (v []Alert, err error)    { return v, r.get("/api/alerts", &v) }
func (r *remote) History(rng string) (v []Point, err error) {
	return v, r.get("/api/history?range="+url.QueryEscape(rng), &v)
}
func (r *remote) Logs(kind string, n int) (v []LogEntry, err error) {
	return v, r.get(fmt.Sprintf("/api/logs?kind=%s&limit=%d", url.QueryEscape(kind), n), &v)
}

func (r *remote) Subscribe(ctx context.Context) <-chan Event {
	ch := make(chan Event, 256)
	go func() {
		defer close(ch)
		for ctx.Err() == nil {
			if r.stream(ctx, ch) == http.StatusUnauthorized {
				r.login()
			}
			select {
			case <-ctx.Done():
			case <-time.After(3 * time.Second):
			}
		}
	}()
	return ch
}

func (r *remote) stream(ctx context.Context, ch chan<- Event) int {
	req, _ := http.NewRequestWithContext(ctx, "GET", r.base+"/api/stream", nil)
	res, err := r.c.Do(req)
	if err != nil {
		return 0
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return res.StatusCode
	}
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(nil, 4<<20)
	name := ""
	for sc.Scan() {
		line := sc.Text()
		if v, ok := strings.CutPrefix(line, "event: "); ok {
			name = v
			continue
		}
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var ev Event
		switch name {
		case "snapshot":
			ev.Snapshot = &Snapshot{}
			err = json.Unmarshal([]byte(data), ev.Snapshot)
		case "log":
			ev.Log = &LogEntry{}
			err = json.Unmarshal([]byte(data), ev.Log)
		case "alert":
			ev.Alert = &Alert{}
			err = json.Unmarshal([]byte(data), ev.Alert)
		default:
			continue
		}
		if err != nil {
			continue
		}
		select {
		case ch <- ev:
		case <-ctx.Done():
			return 0
		}
	}
	return res.StatusCode
}
