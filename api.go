package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
)

// The status page for dashboards. `platter api` answers a few questions over HTTPS and
// changes nothing. It only runs while there is a key, and systemd takes away every
// right it does not need.

const (
	apiPort = 7528 // PLAT on a phone
	apiUnit = "platter-api.service"
	apiCert = etcDir + "/api.crt"
	apiPriv = etcDir + "/api.key"
)

type API struct {
	Port int      `json:"port,omitempty"`
	Keys []APIKey `json:"keys,omitempty"`
}

// APIKey holds only a fingerprint, so the settings file gives no key away.
type APIKey struct {
	Name string    `json:"name"`
	Hash string    `json:"sha256"`
	Made time.Time `json:"made"`
}

func (a API) port() int {
	if a.Port < 1 || a.Port > 65535 {
		return apiPort
	}
	return a.Port
}

func (a API) knows(key string) bool {
	h, ok := []byte(keyHash(key)), 0
	for _, k := range a.Keys {
		ok |= subtle.ConstantTimeCompare(h, []byte(k.Hash))
	}
	return ok == 1
}

func newKey() string {
	b := make([]byte, 20)
	rand.Read(b)
	return "platter_" + hex.EncodeToString(b)
}

func keyHash(key string) string {
	h := sha256.Sum256([]byte(key))
	return hex.EncodeToString(h[:])
}

// ---- What it answers ----

type apiPool struct {
	Name    string  `json:"name"`
	State   string  `json:"state"`
	Healthy bool    `json:"healthy"`
	Used    int64   `json:"used"`
	Free    int64   `json:"free"`
	Total   int64   `json:"total"`
	Percent float64 `json:"percent"`
}

type apiStatus struct {
	Host    string     `json:"host"`
	Version string     `json:"version"`
	Status  string     `json:"status"` // ok, warning or critical
	Load    [3]float64 `json:"load"`
	Uptime  int64      `json:"uptime"` // seconds
	Alerts  int        `json:"alerts"`
	Pools   []apiPool  `json:"pools"`

	sevs  []string // of the open alerts
	blind error    // why nothing is known about the pools
}

func apiRead(c *Config) *apiStatus {
	n := &NAS{cfg: c, alerts: loadAlerts()}
	err := n.readPools(&HealthFile{})
	if err == nil && len(n.pools) > 0 {
		err = n.readSizes()
	}
	s := newStatus(n, err)
	for i, x := range strings.Fields(readStr("/proc/loadavg")) {
		if i < 3 {
			s.Load[i] = atof(x)
		}
	}
	if f := strings.Fields(readStr("/proc/uptime")); len(f) > 0 {
		s.Uptime = int64(atof(f[0]))
	}
	s.Host = readStr("/proc/sys/kernel/hostname")
	return s
}

// readSizes is the small part of readShares that is about the pools themselves.
func (n *NAS) readSizes() error {
	out, err := read("zfs", "list", "-Hp", "-d", "0", "-o", "name,used,available")
	if err != nil {
		return err
	}
	for _, l := range strings.Split(string(out), "\n") {
		if f := strings.Fields(l); len(f) == 3 {
			if p := n.pool(f[0]); p != nil {
				p.used = atof(f[1]) / tib
				p.size = p.used + atof(f[2])/tib
			}
		}
	}
	return nil
}

func newStatus(n *NAS, blind error) *apiStatus {
	s := &apiStatus{Version: version, Status: "ok", Pools: []apiPool{}, blind: blind}
	worse := func(to string) {
		if s.Status != "critical" {
			s.Status = to
		}
	}
	for _, a := range n.alerts {
		if a.Acked || a.Sev == "info" {
			continue
		}
		s.sevs = append(s.sevs, a.Sev)
		if a.Sev == "bad" {
			worse("critical")
		} else {
			worse("warning")
		}
	}
	s.Alerts = len(s.sevs)
	if blind != nil {
		worse("critical")
		return s
	}
	for _, p := range n.pools {
		x := apiPool{Name: p.name, State: p.state, Healthy: p.state == "ONLINE" && p.errors == 0,
			Used: int64(p.used * tib), Free: int64(p.free() * tib), Percent: math.Round(p.full()*1000) / 10}
		x.Total = x.Used + x.Free
		s.Pools = append(s.Pools, x)
	}
	for _, name := range n.cfg.Pools { // the ones that did not come up
		if n.pool(name) == nil {
			s.Pools = append(s.Pools, apiPool{Name: name, State: "MISSING"})
		}
	}
	for _, p := range s.Pools {
		if !p.Healthy {
			worse("critical")
		}
	}
	return s
}

// truenas gives the same facts in the words of TrueNAS, for dashboards that have a
// widget for that. Only the parts those look at are there.
func (s *apiStatus) truenas(what string) any {
	type m map[string]any
	list := []m{}
	switch what {
	case "system/info":
		return m{"version": appName + " " + version, "hostname": s.Host, "loadavg": s.Load, "uptime_seconds": s.Uptime}
	case "alert/list":
		for _, x := range s.sevs {
			list = append(list, m{"level": map[string]string{"bad": "CRITICAL", "warn": "WARNING"}[x], "dismissed": false})
		}
	case "pool":
		for _, p := range s.Pools {
			list = append(list, m{"name": p.Name, "status": p.State, "healthy": p.Healthy})
		}
	case "pool/dataset":
		for _, p := range s.Pools {
			list = append(list, m{"id": p.Name, "name": p.Name, "pool": p.Name, "type": "FILESYSTEM", "used": m{"parsed": p.Used}, "available": m{"parsed": p.Free}})
		}
	}
	return list
}

type apiServer struct {
	settings func() (*Config, error)
	look     func(*Config) *apiStatus

	sync.Mutex
	last  *apiStatus
	until time.Time
}

// status looks at the server at most once in a few seconds, however many ask. When
// that was slow, as with a pool that lost its disks, the answer is kept for longer.
func (s *apiServer) status(c *Config) *apiStatus {
	s.Lock()
	defer s.Unlock()
	if t := time.Now(); s.last == nil || t.After(s.until) {
		s.last = s.look(c)
		s.until = time.Now().Add(max(5*time.Second, 2*time.Since(t)))
	}
	return s.last
}

func (s *apiServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	no := func(code int, why string) {
		h.Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(map[string]string{"error": why})
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		no(http.StatusMethodNotAllowed, "this only answers questions")
		return
	}
	if r.URL.Path == "/" { // only says that it is there, for uptime checks
		h.Set("Content-Type", "text/plain; charset=utf-8")
		io.WriteString(w, appName+"\n")
		return
	}
	// Read each time, so a removed key stops working at once.
	c, err := s.settings()
	if err != nil {
		no(http.StatusServiceUnavailable, "the settings file is damaged")
		return
	}
	key := r.Header.Get("X-API-Key")
	if kind, k, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok && strings.EqualFold(kind, "Bearer") {
		key = strings.TrimSpace(k)
	}
	if !c.API.knows(key) {
		h.Set("WWW-Authenticate", "Bearer")
		no(http.StatusUnauthorized, "that needs a key made in Platter")
		return
	}
	old, truenas := strings.CutPrefix(r.URL.Path, "/api/v2.0/")
	if r.URL.Path != "/api/status" && !(truenas && slices.Contains([]string{"system/info", "alert/list", "pool", "pool/dataset"}, old)) {
		no(http.StatusNotFound, "nothing here")
		return
	}
	st := s.status(c)
	if st.blind != nil && old != "system/info" && old != "alert/list" {
		logErr("api: %s", oneLine(st.blind.Error()))
		no(http.StatusServiceUnavailable, "ZFS does not answer")
		return
	}
	h.Set("Content-Type", "application/json")
	if truenas {
		json.NewEncoder(w).Encode(st.truenas(old))
		return
	}
	json.NewEncoder(w).Encode(st)
}

func logErr(f string, v ...any) { fmt.Printf(f+"\n", v...) } // systemd keeps it

func serveAPI() error {
	c, err := loadConfig()
	if err != nil {
		return err
	}
	if len(c.API.Keys) == 0 {
		return nil // nobody could ask anything
	}
	s := &http.Server{Addr: ":" + strconv.Itoa(c.API.port()), Handler: &apiServer{settings: loadConfig, look: apiRead},
		ReadTimeout: 10 * time.Second, WriteTimeout: 90 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10}
	return s.ListenAndServeTLS(apiCert, apiPriv)
}

// ownCert makes the certificate the status page uses, unless there is one. It vouches for
// itself, so it keeps others from reading along but proves nothing to who does not know it.
func ownCert(crt, priv string, now time.Time) error {
	if exists(crt) || exists(priv) {
		if _, err := tls.LoadX509KeyPair(crt, priv); err != nil {
			return fmt.Errorf("%s and %s do not work together. Remove both to get new ones: %w", crt, priv, err)
		}
		return nil
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	nr, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return err
	}
	host, _ := os.Hostname()
	c := &x509.Certificate{SerialNumber: nr, Subject: pkix.Name{CommonName: host, Organization: []string{appName}}, DNSNames: []string{host},
		NotBefore: now.Add(-24 * time.Hour), NotAfter: now.AddDate(20, 0, 0), KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true}
	as, _ := net.InterfaceAddrs()
	for _, a := range as {
		if n, ok := a.(*net.IPNet); ok && n.IP.IsGlobalUnicast() {
			c.IPAddresses = append(c.IPAddresses, n.IP)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, c, c, k.Public(), k)
	if err != nil {
		return err
	}
	kb, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return err
	}
	if err := writeFile(priv, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}), 0600); err != nil {
		return err
	}
	if err := writeFile(crt, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0644); err != nil {
		os.Remove(priv) // half a pair would be in the way the next time
		return err
	}
	return nil
}

// ---- Setting it up ----

// apiSteps saves the settings and has the service run only while there is a key.
func apiSteps(c *Config) []Step {
	plan := []Step{c.save(), file("/etc/systemd/system/"+apiUnit, units[apiUnit], 0644), cmd("systemctl", "daemon-reload")}
	if len(c.API.Keys) == 0 {
		return append(plan, cmd("systemctl", "disable", "--now", apiUnit))
	}
	port := c.API.port()
	return append(plan, do("make a certificate in "+apiCert+", unless there is one", func() error { return ownCert(apiCert, apiPriv, time.Now()) }),
		cmd("systemctl", "enable", apiUnit), cmd("systemctl", "restart", apiUnit),
		do(fmt.Sprintf("see if it answers on port %d", port), func() error { return apiAnswers(port) }))
}

func apiAnswers(port int) error {
	quick := &http.Client{Timeout: time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} // it only asks this machine if it is there
	for i := 0; i < 50; i++ {
		if r, err := quick.Get(fmt.Sprintf("https://127.0.0.1:%d/", port)); err == nil {
			b, _ := io.ReadAll(io.LimitReader(r.Body, 100))
			r.Body.Close()
			if string(b) == appName+"\n" {
				return nil
			}
			return errors.New("something else answers there. Pick another port")
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("it does not. journalctl -u " + apiUnit + " says why")
}

func (a *App) apiText() string {
	x := a.n.cfg.API
	if len(x.Keys) == 0 {
		return "off, for Homepage and others"
	}
	return fmt.Sprintf("%s, on port %d", count(len(x.Keys), "key", "keys"), x.port())
}

func (a *App) apiMenu() {
	x := a.n.cfg.API
	var it []item
	for _, k := range x.Keys {
		it = append(it, item{k.Name, "made " + k.Made.Format("2 Jan 2006") + ", enter to remove", func() { a.dropAPIKey(k) }})
	}
	it = append(it, item{"Make a key", "lets a dashboard see how things are", func() { a.push(a.apiKeyForm()) }})
	if len(x.Keys) > 0 {
		it = append(it, item{"Port", strconv.Itoa(x.port()), func() { a.push(a.apiPortForm()) }})
	}
	a.push(&Menu{title: "Status for dashboards", items: it})
}

const badPort = "A port is a number from 1024 to 65535"

func portOf(s string) (int, string) {
	p, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || p < 1024 || p > 65535 {
		return 0, badPort
	}
	l, err := net.Listen("tcp", ":"+strconv.Itoa(p))
	if err != nil {
		return 0, "Something on this server uses that port already"
	}
	l.Close()
	return p, ""
}

func (a *App) apiKeyForm() *Form {
	off := len(a.n.cfg.API.Keys) == 0
	return &Form{title: "Make a key", button: "continue",
		fields: []*Field{
			{label: "What is it for", kind: kText, hint: "Such as homepage"},
			{label: "Port", kind: kText, text: strconv.Itoa(a.n.cfg.API.port()), show: func(*Form) bool { return off }},
		},
		note: func(*Form) string {
			return "Whoever has the key can see load, uptime, the number of alerts and how full each pool is. Nothing can be changed with it. The connection is encrypted, with a certificate Platter makes itself."
		},
		submit: func(f *Form) string {
			name := strings.TrimSpace(f.get("What is it for").text)
			if !goodName.MatchString(name) {
				return "Give it a short name: small letters, digits and -"
			}
			c := a.n.cfg.clone()
			if slices.ContainsFunc(c.API.Keys, func(k APIKey) bool { return k.Name == name }) {
				return "There is a key called " + name + " already"
			}
			if off {
				p, e := portOf(f.get("Port").text)
				if e != "" {
					return e
				}
				if c.API.Port = p; p == apiPort {
					c.API.Port = 0
				}
			}
			key := newKey()
			c.API.Keys = append(c.API.Keys, APIKey{name, keyHash(key), time.Now().Truncate(time.Second)})
			plan := apiSteps(c)
			a.pop()
			a.push(&Confirm{title: "Make a key for " + name + "?", text: []string{"You see the key once, right after this."}, cmds: show(plan),
				yes: func() { a.run(plan, "", func() { a.push(a.showKey(name, key)) }) }})
			return ""
		}}
}

func (a *App) apiPortForm() *Form {
	now := a.n.cfg.API.port()
	return &Form{title: "Port for dashboards", button: "continue", fields: []*Field{{label: "Port", kind: kText, text: strconv.Itoa(now)}},
		note: func(*Form) string { return "Dashboards that use the old port have to be changed too." },
		submit: func(f *Form) string {
			if strings.TrimSpace(f.get("Port").text) == strconv.Itoa(now) {
				a.pop()
				a.say("Nothing changed")
				return ""
			}
			p, e := portOf(f.get("Port").text)
			if e != "" {
				return e
			}
			c := a.n.cfg.clone()
			c.API.Port = p
			a.pop()
			a.confirmSave("port", apiSteps(c))
			return ""
		}}
}

func (a *App) dropAPIKey(k APIKey) {
	c := a.n.cfg.clone()
	c.API.Keys = slices.DeleteFunc(c.API.Keys, func(x APIKey) bool { return x.Hash == k.Hash })
	plan := []Step{c.save()}
	text := "Whatever uses it can't see this server any more, right away."
	if len(c.API.Keys) == 0 {
		plan = apiSteps(c)
		text += " It is the last key, so the service stops too."
	}
	a.push(&Confirm{title: "Remove the key for " + k.Name + "?", text: []string{text}, cmds: show(plan), yes: func() { a.run(plan, "Removed", nil) }})
}

// KeyView shows a new key, with what Homepage needs to use it.
type KeyView struct {
	Viewer
	secret string
}

func (v *KeyView) key(a *App, k, text string) {
	switch k {
	case "c":
		a.cmds = append(a.cmds, tea.SetClipboard(v.secret))
		a.say("Sent to your terminal's clipboard. Not every terminal takes it")
	case "esc":
		a.pop()
	case "up", "down", "pgup", "pgdown":
		v.Viewer.key(a, k, text)
	}
}

func (v *KeyView) draw(a *App, scr Area) {
	v.Viewer.draw(a, scr)
	b := center(scr, min(76, scr.w-2), min(len(v.lines)+4, scr.h-2))
	a.keys(b, []hint{{"esc", "I have it"}, {"c", "copy the key"}})
}

func (a *App) showKey(name, key string) *KeyView {
	host, _, _ := strings.Cut(a.n.net4.Addr, "/")
	if host == "" {
		host = a.n.host
	}
	url := fmt.Sprintf("https://%s:%d", host, a.n.cfg.API.port())
	l := append([]string{"== The key", key, ""}, wrap("Copy it now, Platter does not keep it. Hold shift to select it with the mouse.", 68)...)
	l = append(l, "", "== For Homepage", "# Platter answers like TrueNAS, so its TrueNAS widget works.",
		"widget:", "  type: truenas", "  version: 1", "  url: "+url, "  key: "+key, "  enablePools: true", "",
		"== For anything else", url+"/api/status", "# with the header  Authorization: Bearer KEY", "# The certificate is Platter's own: "+apiCert)
	return &KeyView{Viewer{title: "The key for " + name, lines: l}, key}
}
