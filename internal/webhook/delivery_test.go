package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/amgazal/relay-queue/internal/application"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amgazal/relay-queue/internal/metrics"
	"github.com/amgazal/relay-queue/internal/worker"
)

const eventID = "550e8400-e29b-41d4-a716-446655440000"
const secret = "0123456789abcdef0123456789abcdef"
const job = `{"destination":"local-demo","event_id":"` + eventID + `","event_type":"ticket.resolved","data":{"ticket_id":"123"}}`

func sender(t *testing.T, url string) *Sender {
	t.Helper()
	cfg, err := json.Marshal(map[string]destination{"local-demo": {url, secret}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewSender(string(cfg), metrics.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}
func TestDelivery(t *testing.T) {
	for _, code := range []int{200, 204, 299, 408, 429, 500, 503, 301, 400, 401, 404} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				body, _ := io.ReadAll(r.Body)
				h := hmac.New(sha256.New, []byte(secret))
				fmt.Fprintf(h, "%s.%s.", r.Header.Get("X-Relay-Timestamp"), eventID)
				h.Write(body)
				if r.Method != "POST" || r.Header.Get("X-Relay-Event-ID") != eventID || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("X-Relay-Signature") != "sha256="+hex.EncodeToString(h.Sum(nil)) || bytes.Contains(body, []byte("destination")) {
					t.Error("invalid signed request")
				}
				w.Header().Set("Location", "/redirected")
				w.WriteHeader(code)
			}))
			defer srv.Close()
			s := sender(t, srv.URL)
			err := s.Deliver(t.Context(), []byte(job))
			permanent := code == 301 || code == 400 || code == 401 || code == 404
			if (err == nil) != (code < 300) || errors.Is(err, worker.ErrPermanent) != permanent || requests.Load() != 1 {
				t.Fatal(err, requests.Load())
			}
		})
	}
}
func TestDestinationAndTransport(t *testing.T) {
	for _, url := range []string{"http://example.com", "file:///tmp/webhook", "https://user@example.com", "https://example.com/?secret=bad"} {
		cfg, _ := json.Marshal(map[string]destination{"x": {url, secret}})
		if _, err := NewSender(string(cfg), metrics.New(nil)); err == nil {
			t.Fatal(url)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.Copy(io.Discard, r.Body); <-r.Context().Done() }))
	s := sender(t, srv.URL)
	for _, bad := range []string{strings.Replace(job, "local-demo", srv.URL, 1), strings.Replace(job, "local-demo", "missing", 1), strings.Replace(job, "event_type", "url", 1)} {
		if err := s.Deliver(t.Context(), []byte(bad)); !errors.Is(err, worker.ErrPermanent) {
			t.Fatal(err)
		}
	}
	s.client.Timeout = 100 * time.Millisecond
	if err := s.Deliver(t.Context(), []byte(job)); err == nil || errors.Is(err, worker.ErrPermanent) {
		t.Fatal(err)
	}
	srv.Close()
	if err := s.Deliver(t.Context(), []byte(job)); err == nil || errors.Is(err, worker.ErrPermanent) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Deliver(ctx, []byte(job)); err == nil {
		t.Fatal("ignored cancellation")
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestBoundedRead(t *testing.T) {
	s := sender(t, "http://127.0.0.1:1")
	reader := strings.NewReader(strings.Repeat("x", responseLimit*2))
	s.client.Transport = transportFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(reader)}, nil
	})
	if err := s.Deliver(t.Context(), []byte(job)); err != nil || reader.Len() != responseLimit {
		t.Fatal(err, reader.Len())
	}
}

func TestApplicationDestination(t *testing.T) {
	const owner = "550e8400-e29b-41d4-a716-446655440000"
	cfg, _ := json.Marshal(map[string]destination{owner + "/local-demo": {"https://127.0.0.1/events", secret}})
	s, err := NewSender(string(cfg), metrics.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Deliver(t.Context(), []byte(job)); !errors.Is(err, worker.ErrPermanent) {
		t.Fatal(err)
	}
	if err := s.Deliver(application.WithID(t.Context(), owner), []byte(job)); err == nil || err.Error() != "webhook transport failure" {
		t.Fatal(err)
	}
	if _, err := dialPublic(t.Context(), "tcp", "169.254.169.254:443"); err == nil || err.Error() != "destination address restricted" {
		t.Fatal(err)
	}
}

func TestRestrictedAddresses(t *testing.T) {
	for _, addr := range []string{"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.0.1", "169.254.169.254", "100.100.100.200", "168.63.129.16", "::1", "::ffff:127.0.0.1", "fd00::1", "fe80::1"} {
		if conn, err := dialPublic(t.Context(), "tcp", net.JoinHostPort(addr, "443")); err == nil {
			conn.Close()
			t.Fatal(addr)
		} else if err.Error() != "destination address restricted" && net.ParseIP(addr).To4() != nil {
			t.Fatal(addr, err)
		}
	}
}

func TestProductionDestinations(t *testing.T) {
	for _, alias := range []string{"legacy", "00000000-0000-0000-0000-000000000000/events"} {
		cfg, _ := json.Marshal(map[string]destination{alias: {"https://example.org/hook", secret}})
		if _, err := NewScopedSender(string(cfg), metrics.New(nil)); err == nil {
			t.Fatal("accepted legacy transport")
		}
	}
	cfg, _ := json.Marshal(map[string]destination{eventID + "/events": {"https://example.org/hook", secret}})
	s, err := NewScopedSender(string(cfg), metrics.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	transport := s.public.Transport.(*http.Transport)
	if transport.Proxy != nil || transport.DialContext == nil || s.public.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Fatal("unsafe scoped transport")
	}
}
