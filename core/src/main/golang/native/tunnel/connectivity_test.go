package tunnel

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/metacubex/mihomo/config"
	"github.com/metacubex/mihomo/hub/executor"
)

func startMinimalHTTPConnectProxy(t *testing.T, hitCount *atomic.Int32, enabled *atomic.Bool) (host string, port int) {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen failed: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hitCount.Add(1)
			if !enabled.Load() {
				http.Error(w, "disabled", http.StatusServiceUnavailable)
				return
			}
			if r.Method == http.MethodConnect {
				dst, err := net.DialTimeout("tcp", r.Host, 2*time.Second)
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadGateway)
					return
				}
				hj, ok := w.(http.Hijacker)
				if !ok {
					_ = dst.Close()
					http.Error(w, "no hijack", http.StatusInternalServerError)
					return
				}
				clientConn, _, err := hj.Hijack()
				if err != nil {
					_ = dst.Close()
					return
				}
				_, _ = clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
				go func() {
					defer dst.Close()
					defer clientConn.Close()
					_, _ = io.Copy(dst, clientConn)
				}()
				go func() {
					defer dst.Close()
					defer clientConn.Close()
					_, _ = io.Copy(clientConn, dst)
				}()
				return
			}
			r.RequestURI = ""
			resp, err := http.DefaultTransport.RoundTrip(r)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			defer resp.Body.Close()
			w.WriteHeader(resp.StatusCode)
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	addr := ln.Addr().(*net.TCPAddr)
	return "127.0.0.1", addr.Port
}

func TestHealthCheckProxyOnlyTestsSpecifiedNode(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/204":
			w.WriteHeader(http.StatusNoContent)
		case "/200":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	var node1Hits, node2Hits, pdNode1Hits, pdNode2Hits atomic.Int32
	var node1Up, node2Up, pd1Up, pd2Up atomic.Bool
	node1Up.Store(false) // Initially down when ApplyConfig runs URLTest's initial check
	node2Up.Store(false)
	pd1Up.Store(true)
	pd2Up.Store(true)

	h1, p1 := startMinimalHTTPConnectProxy(t, &node1Hits, &node1Up)
	h2, p2 := startMinimalHTTPConnectProxy(t, &node2Hits, &node2Up)
	ph1, pp1 := startMinimalHTTPConnectProxy(t, &pdNode1Hits, &pd1Up)
	ph2, pp2 := startMinimalHTTPConnectProxy(t, &pdNode2Hits, &pd2Up)

	rawCfg := fmt.Sprintf(`
mode: rule
proxies:
  - { name: "Node-1", type: http, server: %s, port: %d }
  - { name: "Node-2", type: http, server: %s, port: %d }

proxy-providers:
  prov1:
    type: inline
    health-check:
      enable: false
      url: "%s/204"
      expected-status: "204"
    payload:
      - { name: "PD-1", type: http, server: %s, port: %d }
      - { name: "PD-2", type: http, server: %s, port: %d }

proxy-groups:
  - name: "Auto"
    type: url-test
    url: "%s/204"
    expected-status: "204"
    interval: 3600
    proxies:
      - "Node-1"
      - "Node-2"
  - name: "ProviderSelect"
    type: select
    use:
      - prov1
  - name: "MainSelect"
    type: select
    url: "%s/204"
    expected-status: "204"
    proxies:
      - "Auto"
      - "Node-1"
      - "Node-2"
  - name: "StrictStatus"
    type: select
    url: "%s/200"
    expected-status: "204"
    proxies:
      - "Node-1"
`, h1, p1, h2, p2, ts.URL, ph1, pp1, ph2, pp2, ts.URL, ts.URL, ts.URL)

	cfg, err := config.Parse([]byte(rawCfg))
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	executor.ApplyConfig(cfg, true)

	// Wait briefly for URLTest's initial startup check to finish, then bring nodes up and reset counters.
	time.Sleep(100 * time.Millisecond)
	node1Up.Store(true)
	node2Up.Store(true)
	node1Hits.Store(0)
	node2Hits.Store(0)
	pdNode1Hits.Store(0)
	pdNode2Hits.Store(0)

	// Prime Auto.Now() cache (10s TTL) while both nodes were previously dead (so Now == Node-1 by fallback)
	beforeAuto := QueryProxyGroup("Auto", Default, nil)
	if beforeAuto.Now != "Node-1" {
		t.Fatalf("expected initial Auto.Now == Node-1, got %s", beforeAuto.Now)
	}

	// 1. Test ONLY "Node-2" in "Auto"
	HealthCheckProxy("Auto", "Node-2")

	if node1Hits.Load() != 0 {
		t.Fatalf("expected Node-1 hits == 0, got %d", node1Hits.Load())
	}
	if node2Hits.Load() != 1 {
		t.Fatalf("expected Node-2 hits == 1, got %d", node2Hits.Load())
	}

	autoGroup := QueryProxyGroup("Auto", Default, nil)
	for _, px := range autoGroup.Proxies {
		switch px.Name {
		case "Node-1":
			if px.Delay != 0xffff {
				t.Fatalf("expected untested/dead Node-1 delay 65535, got %d", px.Delay)
			}
		case "Node-2":
			if px.Delay <= 0 || px.Delay >= 0xffff {
				t.Fatalf("expected valid delay for Node-2, got %d", px.Delay)
			}
		}
	}
	// Verify URLTest fastSingle cache was reset so Now() switched immediately to Node-2
	if autoGroup.Now != "Node-2" {
		t.Fatalf("expected Auto.Now == Node-2 immediately after single-node test, got %s", autoGroup.Now)
	}

	// 2. Provider node cold start: test ONLY "PD-2" in "ProviderSelect"
	HealthCheckProxy("ProviderSelect", "PD-2")
	if pdNode1Hits.Load() != 0 {
		t.Fatalf("expected PD-1 hits == 0, got %d", pdNode1Hits.Load())
	}
	if pdNode2Hits.Load() != 1 {
		t.Fatalf("expected PD-2 hits == 1, got %d", pdNode2Hits.Load())
	}
	pdGroup := QueryProxyGroup("ProviderSelect", Default, nil)
	for _, px := range pdGroup.Proxies {
		if px.Name == "PD-1" && px.Delay != 0xffff {
			t.Fatalf("expected untested PD-1 delay 65535, got %d", px.Delay)
		}
		if px.Name == "PD-2" && (px.Delay <= 0 || px.Delay >= 0xffff) {
			t.Fatalf("expected valid PD-2 delay, got %d", px.Delay)
		}
	}

	// 3. Sub-group item: test "Auto" inside "MainSelect" — must NOT test Node-1!
	beforeNode1 := node1Hits.Load()
	beforeNode2 := node2Hits.Load()
	HealthCheckProxy("MainSelect", "Auto")
	if node1Hits.Load() != beforeNode1 {
		t.Fatalf("testing sub-group Auto must not test unselected Node-1 (got %d -> %d)", beforeNode1, node1Hits.Load())
	}
	if node2Hits.Load() != beforeNode2+1 {
		t.Fatalf("testing sub-group Auto should dial active Node-2 once (got %d -> %d)", beforeNode2, node2Hits.Load())
	}
	mainGroup := QueryProxyGroup("MainSelect", Default, nil)
	for _, px := range mainGroup.Proxies {
		if px.Name == "Auto" && (px.Delay <= 0 || px.Delay >= 0xffff) {
			t.Fatalf("expected valid delay on sub-group Auto, got %d", px.Delay)
		}
	}

	// 4. Expected-status mismatch: StrictStatus expects 204 but server returns 200 -> should mark dead (65535)
	HealthCheckProxy("StrictStatus", "Node-1")
	strictGroup := QueryProxyGroup("StrictStatus", Default, nil)
	if len(strictGroup.Proxies) != 1 || strictGroup.Proxies[0].Delay != 0xffff {
		t.Fatalf("expected failed status check delay 65535, got %+v", strictGroup.Proxies[0])
	}
}
