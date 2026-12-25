// A small server for games played on one TV with phones as controllers.
// The game itself runs in the TV page; this program only passes messages between the TV and the phones.
package main

import (
	"embed"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"rsc.io/qr"
)

//go:embed web
var web embed.FS

type client struct {
	conn *websocket.Conn
	out  chan []byte
	once sync.Once
}

func (c *client) send(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	select {
	case c.out <- b:
	default: // too slow to keep up: drop it, the page reconnects by itself
		c.close()
	}
}

func (c *client) close() { c.once.Do(func() { c.conn.Close() }) }

type player struct {
	Pid    int    `json:"pid"`
	Name   string `json:"name"`
	Color  int    `json:"color"`
	Online bool   `json:"online"`
	key    string
	c      *client
}

type room struct {
	sync.Mutex
	tv      *client
	players []*player
	phones  map[*client]*player // nil until the phone has a name
	next    int
	state   json.RawMessage // the last state the TV sent, for phones that join late
	url     string
}

type message struct {
	T    string          `json:"t"`
	Name string          `json:"name,omitempty"`
	To   int             `json:"to,omitempty"`
	D    json.RawMessage `json:"d,omitempty"`
}

func (r *room) list() map[string]any {
	l := []player{}
	for _, p := range r.players {
		l = append(l, player{Pid: p.Pid, Name: p.Name, Color: p.Color, Online: p.c != nil})
	}
	return map[string]any{"t": "players", "list": l}
}

func (r *room) toTV(v any) {
	if r.tv != nil {
		r.tv.send(v)
	}
}

func (r *room) color() int {
	used := map[int]int{}
	for _, p := range r.players {
		used[p.Color]++
	}
	c := make([]int, 10)
	for i := range c {
		c[i] = i
	}
	sort.SliceStable(c, func(a, b int) bool { return used[c[a]] < used[c[b]] })
	return c[0]
}

func cleanName(s string) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > 14 {
		r = r[:14]
	}
	return strings.TrimSpace(string(r))
}

func (r *room) join(c *client, key, name string) {
	name = cleanName(name)
	if name == "" {
		c.send(map[string]any{"t": "err", "e": "name"})
		return
	}
	var me *player
	for _, p := range r.players {
		if p.key == key {
			me = p
		} else if strings.EqualFold(p.Name, name) {
			c.send(map[string]any{"t": "err", "e": "taken"})
			return
		}
	}
	if me == nil {
		if len(r.players) >= 40 {
			c.send(map[string]any{"t": "err", "e": "full"})
			return
		}
		r.next++
		me = &player{Pid: r.next, Color: r.color(), key: key}
		r.players = append(r.players, me)
	}
	me.Name = name
	r.attach(c, me)
}

func (r *room) attach(c *client, p *player) {
	if p.c != nil && p.c != c {
		r.phones[p.c] = nil
		p.c.close()
	}
	p.c = c
	r.phones[c] = p
	c.send(map[string]any{"t": "you", "pid": p.Pid, "name": p.Name, "color": p.Color})
	if r.state != nil {
		c.send(map[string]any{"t": "state", "d": r.state})
	}
	r.toTV(r.list())
}

func (r *room) fromTV(m message) {
	switch m.T {
	case "state":
		r.state = m.D
		for c, p := range r.phones {
			if p != nil {
				c.send(map[string]any{"t": "state", "d": m.D})
			}
		}
	case "msg":
		for _, p := range r.players {
			if p.c != nil && (m.To == 0 || m.To == p.Pid) {
				p.c.send(map[string]any{"t": "msg", "d": m.D})
			}
		}
	case "kick":
		for i, p := range r.players {
			if p.Pid == m.To {
				if p.c != nil {
					r.phones[p.c] = nil
					p.c.send(map[string]any{"t": "kicked"})
				}
				r.players = append(r.players[:i], r.players[i+1:]...)
				break
			}
		}
		r.toTV(r.list())
	}
}

var upgrader = websocket.Upgrader{ReadBufferSize: 2048, WriteBufferSize: 4096} // same-origin only by default

func (r *room) ws(w http.ResponseWriter, req *http.Request) {
	isTV := req.URL.Query().Get("role") == "tv"
	key := req.URL.Query().Get("key")
	if !isTV && len(key) < 16 {
		http.Error(w, "key", http.StatusBadRequest)
		return
	}
	conn, err := upgrader.Upgrade(w, req, nil)
	if err != nil {
		return
	}
	c := &client{conn: conn, out: make(chan []byte, 256)}
	go func() { // the only writer of this connection
		t := time.NewTicker(4 * time.Second)
		defer t.Stop()
		defer c.close()
		for {
			select {
			case b, ok := <-c.out:
				if !ok {
					return
				}
				_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
				if conn.WriteMessage(websocket.TextMessage, b) != nil {
					return
				}
			case <-t.C:
				if conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(3*time.Second)) != nil {
					return
				}
			}
		}
	}()

	r.Lock()
	if isTV {
		if r.tv != nil {
			r.tv.send(map[string]any{"t": "replaced"})
		}
		r.tv = c
		c.send(map[string]any{"t": "hello", "url": r.url})
		c.send(r.list())
	} else {
		r.phones[c] = nil
		known := false
		for _, p := range r.players {
			if p.key == key {
				r.attach(c, p)
				known = true
			}
		}
		if !known {
			c.send(map[string]any{"t": "who"})
		}
	}
	r.Unlock()

	limit := int64(16 << 10)
	if isTV {
		limit = 256 << 10
	}
	conn.SetReadLimit(limit)
	alive := func() { _ = conn.SetReadDeadline(time.Now().Add(12 * time.Second)) }
	alive()
	conn.SetPongHandler(func(string) error { alive(); return nil })
	for {
		_, b, err := conn.ReadMessage()
		if err != nil {
			break
		}
		alive()
		var m message
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		r.Lock()
		if isTV {
			if r.tv == c {
				r.fromTV(m)
			}
		} else if m.T == "join" {
			r.join(c, key, m.Name)
		} else if p := r.phones[c]; p != nil && m.T == "x" {
			r.toTV(map[string]any{"t": "x", "from": p.Pid, "d": m.D})
		}
		r.Unlock()
	}
	r.Lock()
	if r.tv == c {
		r.tv = nil
	}
	if p := r.phones[c]; p != nil && p.c == c {
		p.c = nil
		r.toTV(r.list())
	}
	delete(r.phones, c)
	close(c.out)
	r.Unlock()
}

func lanIP() string {
	// No packet is sent: this only asks the system which address it would use.
	if c, err := net.Dial("udp", "192.0.2.1:9"); err == nil {
		defer c.Close()
		if ip := c.LocalAddr().(*net.UDPAddr).IP; !ip.IsLoopback() {
			return ip.String()
		}
	}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsPrivate() {
			return n.IP.String()
		}
	}
	return "127.0.0.1"
}

func qrSVG(text string) string {
	code, err := qr.Encode(text, qr.M)
	if err != nil {
		return ""
	}
	var b strings.Builder
	n := code.Size + 6
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="-3 -3 %d %d" shape-rendering="crispEdges"><path fill="#fff" d="M-3-3h%dv%dh-%dz"/><path fill="#111" d="`, n, n, n, n, n)
	for y := 0; y < code.Size; y++ {
		for x := 0; x < code.Size; x++ {
			if code.Black(x, y) {
				fmt.Fprintf(&b, "M%d %dh1v1h-1z", x, y)
			}
		}
	}
	return b.String() + `"/></svg>`
}

func openBrowser(url string) {
	switch runtime.GOOS {
	case "windows":
		_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	case "darwin":
		_ = exec.Command("open", url).Start()
	default:
		_ = exec.Command("xdg-open", url).Start()
	}
}

func main() {
	var ln net.Listener
	var err error
	port := defaultPort
	for ; port < defaultPort+20; port++ {
		if ln, err = net.Listen("tcp", fmt.Sprintf(":%d", port)); err == nil {
			break
		}
	}
	if err != nil {
		log.Fatal("No free port: ", err)
	}
	r := &room{phones: map[*client]*player{}, url: fmt.Sprintf("http://%s:%d", lanIP(), port)}
	mux := http.NewServeMux()
	kinds := map[string]string{"html": "text/html; charset=utf-8", "js": "text/javascript; charset=utf-8", "css": "text/css; charset=utf-8"}
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		file := strings.TrimPrefix(req.URL.Path, "/")
		switch file {
		case "":
			file = "phone.html"
		case "tv":
			file = "tv.html"
		}
		b, err := web.ReadFile("web/" + file)
		if err != nil {
			http.Redirect(w, req, "/", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", kinds[file[strings.LastIndex(file, ".")+1:]])
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(b)
	})
	mux.HandleFunc("/qr.svg", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		fmt.Fprint(w, qrSVG(r.url))
	})
	mux.HandleFunc("/ws", r.ws)
	fmt.Printf("\n  %s\n\n  TV / ekranas / экран:          %s/tv\n  Phones / telefonai / телефоны: %s\n\n  Keep this window open. Neuždaryk šio lango. Не закрывайте это окно.\n\n", appName, r.url, r.url)
	if os.Getenv("NO_BROWSER") == "" {
		openBrowser(fmt.Sprintf("http://localhost:%d/tv", port))
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(srv.Serve(ln))
}
