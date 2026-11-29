package main

import (
	"log"
	"net"
	"net/netip"
	"sync"
	"time"
)

// maxPerSource bounds the connections one source (an IPv4 address, or an
// IPv6 -ipv6-prefix network) holds open at once: one host could otherwise
// take every one of maxConnections, keeping each alive with a request a
// minute, and lock everyone else out (audit M13). A participant's program
// uses one or two.
const maxPerSource = 32

// maxPerNetwork6 bounds the connections from one IPv6 /48, a site's
// usual delegation: a host given a /56 or a /48 holds hundreds of /64s,
// and maxPerSource from each would take every connection.
const maxPerNetwork6 = 128

// perSource is a listener that closes a new connection from a source that
// holds maxPerSource open already. Connections from exempt (the trusted
// proxies, through which everyone comes) are not counted.
type perSource struct {
	net.Listener
	exempt     []netip.Prefix
	ipv6Prefix int
	log        *log.Logger

	mu      sync.Mutex
	open    map[netip.Prefix]int       // per source, and per IPv6 /48
	lastLog map[netip.Prefix]time.Time // per source refused, when last logged
}

// limitPerSource wraps ln in a perSource.
func limitPerSource(ln net.Listener, exempt []netip.Prefix, ipv6Prefix int, logger *log.Logger) *perSource {
	return &perSource{Listener: ln, exempt: exempt, ipv6Prefix: ipv6Prefix, log: logger,
		open: map[netip.Prefix]int{}, lastLog: map[netip.Prefix]time.Time{}}
}

// Accept returns the next connection from a source with room, closing
// those from sources without.
func (l *perSource) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		keys := l.sources(c.RemoteAddr())
		if len(keys) == 0 {
			return c, nil
		}
		l.mu.Lock()
		if full, max := l.full(keys); full.IsValid() {
			if now := time.Now(); now.Sub(l.lastLog[full]) >= time.Minute {
				l.lastLog[full] = now
				l.log.Printf("refusing connections from %s: it holds %d open already", full, max)
			}
			l.mu.Unlock()
			_ = c.Close() // refused: there is nothing to tell it
			continue
		}
		for _, k := range keys {
			l.open[k]++
		}
		l.mu.Unlock()
		return &countedConn{Conn: c, done: func() { l.release(keys) }}, nil
	}
}

// full returns the first of keys at its bound, and the bound; an invalid
// prefix when none is. l.mu is held.
func (l *perSource) full(keys []netip.Prefix) (netip.Prefix, int) {
	for i, k := range keys {
		max := maxPerSource
		if i > 0 {
			max = maxPerNetwork6
		}
		if l.open[k] >= max {
			return k, max
		}
	}
	return netip.Prefix{}, 0
}

// release counts a connection from keys closed.
func (l *perSource) release(keys []netip.Prefix) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, k := range keys {
		if l.open[k]--; l.open[k] <= 0 {
			delete(l.open, k)
			delete(l.lastLog, k)
		}
	}
}

// sources are what a connection from addr counts against: its source (an
// IPv4 address, or an IPv6 -ipv6-prefix network), and for IPv6 its /48,
// once when the two are one (an -ipv6-prefix of 48 or wider); none when it
// comes from an exempt address.
func (l *perSource) sources(addr net.Addr) []netip.Prefix {
	ap, err := netip.ParseAddrPort(addr.String())
	if err != nil {
		return nil
	}
	ip := ap.Addr().Unmap().WithZone("")
	for _, p := range l.exempt {
		if p.Contains(ip) {
			return nil
		}
	}
	if !ip.Is6() {
		return []netip.Prefix{netip.PrefixFrom(ip, 32)}
	}
	src, err := ip.Prefix(l.ipv6Prefix)
	if err != nil {
		return nil
	}
	site, err := ip.Prefix(min(48, l.ipv6Prefix))
	if err != nil {
		return nil
	}
	if site == src {
		return []netip.Prefix{src}
	}
	return []netip.Prefix{src, site}
}

// countedConn is a connection that tells its listener when it closes, once.
type countedConn struct {
	net.Conn
	once sync.Once
	done func()
}

func (c *countedConn) Close() error {
	c.once.Do(c.done)
	return c.Conn.Close()
}
