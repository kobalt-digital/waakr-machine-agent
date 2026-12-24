package agent

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

type liveMessage struct {
	Type   string  `json:"type"`
	Ticket string  `json:"ticket,omitempty"`
	Stream string  `json:"stream_id,omitempty"`
	From   int64   `json:"from,omitempty"`
	Points []Point `json:"points,omitempty"`
	Last   bool    `json:"last,omitempty"`
}

// liveBase is where an installation asks for tickets and opens its socket.
// Waakr serves live readings on a host of their own, so its ping host can
// move without them. The key only goes to these fixed addresses or to the
// address the installation already reports to.
func liveBase(base string) string {
	switch base {
	case "https://ping.waakr.com", "https://api.waakr.com", "https://pingpong.kobaltdigital.nl":
		return "https://live.waakr.com"
	case "https://api.acc.waakr.com":
		return "https://ping.acc.waakr.com"
	}
	return base
}

// A ticket may only go to the socket of the host that issued it.
func socketURL(live, advertised string) (string, error) {
	local := strings.Replace(live, "http", "ws", 1) + "/live/v1/machine"
	if advertised != "" && advertised != local {
		return "", errors.New("untrusted live address")
	}
	return local, nil
}

func (r *Runner) ticket(ctx context.Context, c Config) (string, string, error) {
	body, _ := json.Marshal(map[string]string{"unix_user": username(parseAccounts(read("/etc/passwd"))), "mode": c.Mode})
	var result struct {
		Ticket string `json:"ticket"`
		URL    string `json:"url"`
	}
	c.URL = liveBase(c.URL)
	status, reason := r.post(ctx, c, "/api/machine/live-sessions", body, &result)
	if status != http.StatusOK || reason != "" || len(result.Ticket) != 64 {
		return "", "", errors.New("live ticket unavailable")
	}
	target, err := socketURL(c.URL, result.URL)
	return result.Ticket, target, err
}

func (r *Runner) maintain(ctx context.Context, c Config, h *History) {
	delay := time.Second
	for ctx.Err() == nil {
		started := time.Now()
		err := r.connect(ctx, c, h)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			statusFile(c, "reconnecting")
		}
		if time.Since(started) > time.Minute {
			delay = time.Second
		}
		wait := delay/2 + time.Duration(rand.Int64N(int64(delay/2)))
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		delay = min(30*time.Second, 2*delay)
	}
}

// liveProxy is the proxy of the environment, when the live connection can use
// it. It cannot speak TLS to a proxy, and then connects as if there is none.
func liveProxy(req *http.Request) (*url.URL, error) {
	proxy, err := http.ProxyFromEnvironment(req)
	if err != nil || proxy == nil || proxy.Scheme == "http" || proxy.Scheme == "socks5" {
		return proxy, err
	}
	return nil, nil
}

func (r *Runner) connect(ctx context.Context, c Config, h *History) error {
	ticket, target, e := r.ticket(ctx, c)
	if e != nil {
		return e
	}
	dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second, Proxy: liveProxy}
	ws, res, e := dialer.DialContext(ctx, target, nil)
	if res != nil {
		res.Body.Close()
	}
	if e != nil {
		return e
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer ws.Close()
	stop := context.AfterFunc(ctx, func() { ws.Close() })
	defer stop()
	ws.SetReadLimit(4096)
	write := func(m liveMessage) error {
		ws.SetWriteDeadline(time.Now().Add(3 * time.Second))
		return ws.WriteJSON(m)
	}
	if e = write(liveMessage{Type: "auth", Ticket: ticket, Stream: h.stream}); e != nil {
		return e
	}
	commands := make(chan liveMessage, 4)
	go func() {
		defer close(commands)
		ws.SetReadDeadline(time.Now().Add(45 * time.Second))
		ws.SetPongHandler(func(string) error { return ws.SetReadDeadline(time.Now().Add(45 * time.Second)) })
		for {
			var m liveMessage
			if ws.ReadJSON(&m) != nil {
				return
			}
			select {
			case commands <- m:
			case <-ctx.Done():
				return
			}
		}
	}()
	refresh := time.NewTicker(60 * time.Second)
	defer refresh.Stop()
	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()
	var sent int64
	watched := false
	flush := func(history bool) error {
		points := h.after(sent, time.Now())
		if len(points) == 0 && history {
			return write(liveMessage{Type: "history", Stream: h.stream, Last: true})
		}
		for len(points) > 0 {
			n := min(len(points), 96)
			kind := "sample"
			if history {
				kind = "history"
			}
			if e := write(liveMessage{Type: kind, Stream: h.stream, Points: points[:n], Last: len(points) == n}); e != nil {
				return e
			}
			sent = points[n-1].Seq
			points = points[n:]
		}
		return nil
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case m, ok := <-commands:
			if !ok {
				return errors.New("live connection closed")
			}
			switch m.Type {
			case "ready":
				statusFile(c, "connected")
			case "renewed":
				statusFile(c, "connected")
			case "watch":
				watched = true
				sent = 0
				if m.Stream == h.stream && m.From > 0 && m.From < 1<<53 {
					sent = m.From
				}
				if e = flush(true); e != nil {
					return e
				}
			case "pause":
				watched = false
			default:
				return errors.New("invalid live command")
			}
		case <-h.changed:
			if watched {
				if e = flush(false); e != nil {
					return e
				}
			}
		case <-refresh.C:
			token, address, err := r.ticket(ctx, c)
			if err != nil || address != target {
				return errors.New("live grant changed")
			}
			if e = write(liveMessage{Type: "renew", Ticket: token}); e != nil {
				return e
			}
		case <-keepalive.C:
			if e = ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(3*time.Second)); e != nil {
				return e
			}
		}
	}
}
func statusFile(c Config, status string) {
	path := c.StateDir + "/live-status"
	if readLimit(path, 40) != status {
		_ = writeFile(path, []byte(status), 0600)
	} else {
		now := time.Now()
		_ = os.Chtimes(path, now, now)
	}
}
