//nolint:gosec // a test program: its addresses come from the person who runs it
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// order is what the driver tells a replica. Times are relative, so the clocks do not have to agree.
type order struct {
	Kill  bool `json:"kill"`
	Down  int  `json:"down"`  // seconds the killed server stays down
	Cut   int  `json:"cut"`   // number of the outage, 0 for none
	InMS  int  `json:"inMs"`  // when the outage starts
	ForMS int  `json:"forMs"` // how long it lasts
}

func supervise() {
	db, key := database()
	host, _ := os.Hostname()
	p := &proxy{target: db.Host, open: map[net.Conn]bool{}}
	if db.Port() == "" {
		p.target += ":3306"
	}
	l, err := net.Listen("tcp", "127.0.0.1:3307")
	if err != nil {
		panic(err)
	}
	go p.serve(l)

	u := *db
	u.Host = l.Addr().String()
	env := append(os.Environ(), "DATABASE_URL="+u.String(), "API_AUTH_ADMIN_KEY="+key)
	var child atomic.Pointer[os.Process]
	var down atomic.Int64
	var stopping atomic.Bool
	go obey(host, key, p, func(seconds int) {
		if c := child.Load(); c != nil {
			down.Store(int64(seconds))
			_ = c.Kill()
		}
	})
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		s := <-stop
		stopping.Store(true)
		if c := child.Load(); c != nil {
			_ = c.Signal(s)
		}
	}()
	for {
		cmd := exec.Command("./app", "server")
		cmd.Env, cmd.Stdout, cmd.Stderr = env, os.Stdout, os.Stderr
		if err := cmd.Start(); err != nil {
			panic(err)
		}
		child.Store(cmd.Process)
		err := cmd.Wait()
		if stopping.Load() {
			return
		}
		pause := time.Duration(down.Swap(0)) * time.Second
		if pause == 0 { // nobody asked for it
			fmt.Println("outage: the server ended by itself:", err)
			tell(key, "/exit?id="+url.QueryEscape(host)+"&why="+url.QueryEscape(fmt.Sprint(err)))
			pause = 2 * time.Second
		}
		time.Sleep(pause)
	}
}

func tell(key, path string) []byte {
	req, _ := http.NewRequest(http.MethodPost, os.Getenv("DRIVER_URL")+path, nil)
	req.Header.Set("X-Outage-Key", key)
	res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close() //nolint:errcheck
	b, _ := io.ReadAll(res.Body)
	return b
}

func obey(host, key string, p *proxy, kill func(int)) {
	last := 0
	for range time.Tick(2 * time.Second) {
		var o order
		if json.Unmarshal(tell(key, "/poll?id="+url.QueryEscape(host)), &o) != nil {
			continue
		}
		if o.Cut != 0 && o.Cut != last {
			last = o.Cut
			go func() {
				time.Sleep(time.Duration(o.InMS) * time.Millisecond)
				p.cut(true)
				time.Sleep(time.Duration(o.ForMS) * time.Millisecond)
				p.cut(false)
			}()
		}
		if o.Kill {
			kill(max(o.Down, 1))
		}
	}
}

// proxy stands between the server and the database. While cut, it ends each connection.
type proxy struct {
	target string
	mu     sync.Mutex
	isCut  bool
	open   map[net.Conn]bool
}

func (p *proxy) cut(on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.isCut = on
	if on {
		for c := range p.open {
			_ = c.Close()
		}
	}
}

func (p *proxy) serve(l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go p.pipe(c)
	}
}

func (p *proxy) pipe(c net.Conn) {
	defer c.Close() //nolint:errcheck
	p.mu.Lock()
	refused := p.isCut
	p.mu.Unlock()
	if refused {
		return
	}
	d, err := net.DialTimeout("tcp", p.target, 5*time.Second)
	if err != nil {
		return
	}
	defer d.Close() //nolint:errcheck
	p.mu.Lock()
	if p.isCut {
		p.mu.Unlock()
		return
	}
	p.open[c], p.open[d] = true, true
	p.mu.Unlock()
	done := make(chan struct{}, 2)
	for _, w := range [][2]net.Conn{{c, d}, {d, c}} {
		go func() {
			_, _ = io.Copy(w[0], w[1])
			done <- struct{}{}
		}()
	}
	<-done
	p.mu.Lock()
	delete(p.open, c)
	delete(p.open, d)
	p.mu.Unlock()
}
