// Package egress is a small forward proxy for the browser worker (issue #155). Chromium sends
// all its traffic through it, and the proxy only dials addresses the policy allows. The check
// runs on the address the socket actually connects to, after name resolution, so redirect hops,
// DNS rebinding, service workers and websockets are covered by the same rule.
package egress

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"sync"
	"syscall"
	"time"
)

// ErrBlocked is returned when the policy refuses the address a connection would use.
var ErrBlocked = errors.New("egress blocked: address not allowed")

const (
	dialTimeout       = 10 * time.Second
	readHeaderTimeout = 10 * time.Second
)

// Proxy is an HTTP forward proxy (plain requests and CONNECT tunnels) listening on loopback.
type Proxy struct {
	ln     net.Listener
	srv    *http.Server
	dialer *net.Dialer
	rp     *httputil.ReverseProxy

	mu      sync.Mutex
	tunnels map[net.Conn]struct{}
}

// Start listens on a random loopback port and serves until Close. allow decides, for each
// address a connection is about to use, whether it may be dialed.
func Start(allow func(netip.Addr) bool) (*Proxy, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("egress proxy listen: %w", err)
	}
	p := &Proxy{ln: ln, tunnels: map[net.Conn]struct{}{}}
	p.dialer = &net.Dialer{Timeout: dialTimeout, Control: controlFor(allow)}
	p.rp = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = pr.In.URL
			pr.Out.Host = pr.In.Host
		},
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           p.dialer.DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          100,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 2 * time.Minute,
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			writeDialError(w, err)
		},
	}
	p.srv = &http.Server{Handler: http.HandlerFunc(p.serve), ReadHeaderTimeout: readHeaderTimeout}
	go func() { _ = p.srv.Serve(ln) }()
	return p, nil
}

// URL is the proxy address to hand to Chromium (--proxy-server).
func (p *Proxy) URL() string { return "http://" + p.ln.Addr().String() }

// Close stops the proxy and cuts open tunnels.
func (p *Proxy) Close() error {
	err := p.srv.Close()
	p.mu.Lock()
	for c := range p.tunnels {
		_ = c.Close()
	}
	p.mu.Unlock()
	return err
}

// controlFor runs after name resolution, once per address the dialer tries, so the address it
// sees is the one the socket connects to.
func controlFor(allow func(netip.Addr) bool) func(network, address string, _ syscall.RawConn) error {
	return func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return fmt.Errorf("%w: %s", ErrBlocked, address)
		}
		if !allow(ap.Addr().Unmap()) {
			return fmt.Errorf("%w: %s", ErrBlocked, ap.Addr())
		}
		return nil
	}
}

func (p *Proxy) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.tunnel(w, r)
		return
	}
	if !r.URL.IsAbs() || (r.URL.Scheme != "http" && r.URL.Scheme != "ws") {
		http.Error(w, "only absolute http URLs and CONNECT are proxied", http.StatusBadRequest)
		return
	}
	if r.URL.Scheme == "ws" {
		r.URL.Scheme = "http"
	}
	p.rp.ServeHTTP(w, r)
}

func (p *Proxy) tunnel(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), dialTimeout)
	upstream, err := p.dialer.DialContext(ctx, "tcp", r.Host)
	cancel()
	if err != nil {
		writeDialError(w, err)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		_ = upstream.Close()
		http.Error(w, "tunnel not supported", http.StatusInternalServerError)
		return
	}
	client, buf, err := hj.Hijack()
	if err != nil {
		_ = upstream.Close()
		return
	}
	if _, err := client.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n")); err != nil {
		_ = client.Close()
		_ = upstream.Close()
		return
	}
	p.track(client, true)
	p.track(upstream, true)
	go p.pipe(client, upstream, buf.Reader)
}

func (p *Proxy) pipe(client, upstream net.Conn, pending io.Reader) {
	defer func() {
		_ = client.Close()
		_ = upstream.Close()
		p.track(client, false)
		p.track(upstream, false)
	}()
	done := make(chan struct{}, 2)
	go func() {
		// Bytes the client sent right after CONNECT may already sit in the server's buffer.
		_, _ = io.Copy(upstream, io.MultiReader(pending, client))
		closeWrite(upstream)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(client, upstream)
		closeWrite(client)
		done <- struct{}{}
	}()
	<-done
	<-done
}

func (p *Proxy) track(c net.Conn, add bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if add {
		p.tunnels[c] = struct{}{}
	} else {
		delete(p.tunnels, c)
	}
}

func closeWrite(c net.Conn) {
	if tc, ok := c.(interface{ CloseWrite() error }); ok {
		_ = tc.CloseWrite()
	}
}

func writeDialError(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrBlocked) {
		http.Error(w, "blocked by the browser worker egress policy", http.StatusForbidden)
		return
	}
	http.Error(w, "upstream connection failed", http.StatusBadGateway)
}
