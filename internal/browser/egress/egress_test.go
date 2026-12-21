package egress

import (
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var allowedAddr = netip.MustParseAddr("127.0.0.1")

// onlyFirstLoopback stands in for the public-address policy: 127.0.0.1 plays a public host and
// every other address (127.0.0.2 included) plays an internal one.
func onlyFirstLoopback(a netip.Addr) bool { return a == allowedAddr }

func serverOn(t *testing.T, ip string, h http.Handler, tlsOn bool) *httptest.Server {
	t.Helper()
	ln, err := net.Listen("tcp", ip+":0")
	require.NoError(t, err)
	srv := httptest.NewUnstartedServer(h)
	srv.Listener = ln
	if tlsOn {
		srv.StartTLS()
	} else {
		srv.Start()
	}
	t.Cleanup(srv.Close)
	return srv
}

func clientVia(t *testing.T, p *Proxy) *http.Client {
	t.Helper()
	u, err := url.Parse(p.URL())
	require.NoError(t, err)
	return &http.Client{Transport: &http.Transport{
		Proxy:           http.ProxyURL(u),
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test servers use self-signed certs
	}}
}

func startProxy(t *testing.T) *Proxy {
	t.Helper()
	p, err := Start(onlyFirstLoopback)
	require.NoError(t, err)
	t.Cleanup(func() { _ = p.Close() })
	return p
}

func body(t *testing.T, res *http.Response) string {
	t.Helper()
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return string(b)
}

func TestProxy_ForwardsToAllowedAddresses(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("hello")) })
	plain := serverOn(t, "127.0.0.1", ok, false)
	secure := serverOn(t, "127.0.0.1", ok, true)
	client := clientVia(t, startProxy(t))

	for _, target := range []string{plain.URL, secure.URL} {
		res, err := client.Get(target)
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, res.StatusCode, target)
		assert.Equal(t, "hello", body(t, res), target)
	}
}

func TestProxy_BlocksDisallowedAddresses(t *testing.T) {
	var hits atomic.Int32
	internal := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); _, _ = w.Write([]byte("secret")) })
	plain := serverOn(t, "127.0.0.2", internal, false)
	secure := serverOn(t, "127.0.0.2", internal, true)
	client := clientVia(t, startProxy(t))

	res, err := client.Get(plain.URL)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, res.StatusCode)
	_ = res.Body.Close()

	_, err = client.Get(secure.URL)
	require.Error(t, err, "CONNECT to a blocked address is refused")

	assert.Zero(t, hits.Load())
}

func TestProxy_BlocksRedirectHopsToDisallowedAddresses(t *testing.T) {
	var hits atomic.Int32
	internal := serverOn(t, "127.0.0.2", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("metadata"))
	}), false)
	public := serverOn(t, "127.0.0.1", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, internal.URL+"/latest/meta-data", http.StatusFound)
	}), false)
	client := clientVia(t, startProxy(t))

	res, err := client.Get(public.URL)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, res.StatusCode, "the redirect hop goes through the proxy and is refused")
	_ = res.Body.Close()
	assert.Zero(t, hits.Load())
}

func TestProxy_ChecksTheResolvedAddressNotTheName(t *testing.T) {
	p, err := Start(func(a netip.Addr) bool { return !a.IsLoopback() })
	require.NoError(t, err)
	defer func() { _ = p.Close() }()
	srv := serverOn(t, "127.0.0.1", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), false)
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())

	res, err := clientVia(t, p).Get("http://localhost:" + port + "/")
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, res.StatusCode, "a name that resolves to a blocked address is refused at dial time")
	_ = res.Body.Close()
}

func TestProxy_RefusesOriginFormRequests(t *testing.T) {
	p := startProxy(t)
	res, err := http.Get(p.URL() + "/")
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, res.StatusCode)
	_ = res.Body.Close()
}
