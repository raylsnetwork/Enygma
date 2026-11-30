package main

import (
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestPerSource (audit M13): one source holds at most maxPerSource
// connections; past them, a new one is closed at once, and one closed makes
// room; a source exempt (a trusted proxy) is not counted.
func TestPerSource(t *testing.T) {
	for _, exempt := range []bool{false, true} {
		raw, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		var ex []netip.Prefix
		if exempt {
			ex = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
		}
		ln := limitPerSource(raw, ex, 64, log.New(io.Discard, "", 0))
		accepted := make(chan net.Conn, 2*maxPerSource)
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				accepted <- c
			}
		}()
		var clients []net.Conn
		for range maxPerSource + 1 {
			c, err := net.Dial("tcp", raw.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			clients = append(clients, c)
		}
		var held []net.Conn
		for range maxPerSource {
			held = append(held, <-accepted)
		}
		extra := clients[maxPerSource]
		wait := 5 * time.Second // closed at once, when counted
		if exempt {
			wait = 300 * time.Millisecond // held open: a read waits it out
		}
		_ = extra.SetReadDeadline(time.Now().Add(wait))
		_, err = extra.Read(make([]byte, 1))
		switch {
		case exempt && err == nil:
			t.Fatal("read from a connection nothing wrote to")
		case exempt:
			if ne, ok := err.(net.Error); !ok || !ne.Timeout() {
				t.Fatalf("a connection from an exempt source: %v, want it held open", err)
			}
		case err != io.EOF:
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				t.Fatalf("connection %d from one source: held open, want it closed", maxPerSource+1)
			}
		}
		if !exempt {
			_ = held[0].Close() // room for one more, closed twice as a server may
			_ = held[0].Close()
			again, err := net.Dial("tcp", raw.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			select {
			case c := <-accepted:
				held = append(held, c)
			case <-time.After(5 * time.Second):
				t.Fatal("a connection closed made no room")
			}
			clients = append(clients, again)
			beyond, err := net.Dial("tcp", raw.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			clients = append(clients, beyond)
			_ = beyond.SetReadDeadline(time.Now().Add(5 * time.Second))
			if _, err := beyond.Read(make([]byte, 1)); err != io.EOF {
				t.Fatalf("one closed twice made room for two: %v", err)
			}
		}
		for _, c := range append(clients, held...) {
			_ = c.Close()
		}
		_ = ln.Close()
	}
}

// TestHSTSBehindAProxy (audit L21): behind a TLS proxy of the operator's
// own, the coordinator's answers tell browsers to come back over HTTPS.
func TestHSTSBehindAProxy(t *testing.T) {
	needsCoordinator(t)
	dir := t.TempDir()
	if code, stdout, stderr := runCommand("phase1-new", "-size", "8", "-out", filepath.Join(dir, "state-0")); code != 0 {
		t.Fatalf("phase1-new: %d\n%s%s", code, stdout, stderr)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	stops := make(chan chan<- os.Signal, 1)
	notify := stopSignals
	stopSignals = func(c chan<- os.Signal) { stops <- c }
	t.Cleanup(func() { stopSignals = notify })
	var out lockedBuffer
	exited := make(chan int, 1)
	go func() {
		exited <- run([]string{"coordinate", "-dir", dir, "-trusted-proxy", "127.0.0.1", "-listen", addr}, &out, &out)
	}()
	var interrupt chan<- os.Signal
	select {
	case interrupt = <-stops:
	case code := <-exited:
		t.Fatalf("coordinate exited %d before serving:\n%s", code, out.String())
	}
	var resp *http.Response
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if resp, err = noKeepAlive.Get("http://" + addr + "/v1/status"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
	_ = resp.Body.Close()
	if got := resp.Header.Get("Strict-Transport-Security"); !strings.HasPrefix(got, "max-age=") {
		t.Fatalf("Strict-Transport-Security %q behind a proxy, want it set", got)
	}
	interrupt <- os.Interrupt
	interrupt <- os.Interrupt
	<-exited
}

// TestSourcesOfIPv6 (audit M13): an IPv6 connection counts against its
// -ipv6-prefix network, and its /48 too, which holds maxPerNetwork6: one
// host given a /56 holds hundreds of /64s.
func TestSourcesOfIPv6(t *testing.T) {
	l := limitPerSource(nil, nil, 64, log.New(io.Discard, "", 0))
	addr := func(s string) net.Addr { return &net.TCPAddr{IP: net.ParseIP(s), Port: 443} }
	a, b, c := l.sources(addr("2001:db8:1:2::1")), l.sources(addr("2001:db8:1:2::9")), l.sources(addr("2001:db8:1:3::1"))
	if len(a) != 2 || a[0] != b[0] || a[0] == c[0] || a[1] != c[1] || a[1] != netip.MustParsePrefix("2001:db8:1::/48") {
		t.Fatalf("sources %v, %v, %v: want one /64 for the first two, one /48 for all three", a, b, c)
	}
	if v4 := l.sources(addr("192.0.2.7")); len(v4) != 1 || v4[0] != netip.MustParsePrefix("192.0.2.7/32") {
		t.Fatalf("IPv4 sources %v, want its address alone", v4)
	}
	// An -ipv6-prefix of 48 or wider: the source is the /48, counted once.
	for _, prefix := range []int{48, 32} {
		wide := limitPerSource(nil, nil, prefix, log.New(io.Discard, "", 0))
		if got := wide.sources(addr("2001:db8:1:2::1")); len(got) != 1 {
			t.Fatalf("-ipv6-prefix %d: sources %v, want one, counted once", prefix, got)
		}
	}
	l.open[a[1]] = maxPerNetwork6 - 1
	if full, _ := l.full(c); full.IsValid() {
		t.Fatalf("a /48 holding %d: full = %v, want room for one more", maxPerNetwork6-1, full)
	}
	l.open[a[1]] = maxPerNetwork6
	if full, _ := l.full(c); full != a[1] {
		t.Fatalf("a /48 holding %d: full = %v, want it", maxPerNetwork6, full)
	}
}

// TestIPv4NetworksWrittenAsIPv6: an IPv4 network written as IPv6 (a
// ::ffff: prefix) is the IPv4 network, as addresses are compared unmapped.
func TestIPv4NetworksWrittenAsIPv6(t *testing.T) {
	got, err := parseProxies("::ffff:192.0.2.0/120, ::ffff:198.51.100.7")
	if err != nil {
		t.Fatal(err)
	}
	if want := []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("198.51.100.7/32")}; !slices.Equal(got, want) {
		t.Fatalf("parsed %v, want %v", got, want)
	}
	if got, err := parseProxies("::ffff:192.0.2.0/24"); err == nil {
		t.Fatalf("an IPv4 network written as IPv6, wider than /96: %v, want it refused", got)
	}
	for _, every := range []string{"::ffff:0:0/96", "0.0.0.0/0", "::/0"} {
		if got, err := parseProxies(every); err == nil {
			t.Errorf("%s, every address: %v, want it refused", every, got)
		}
	}
}
