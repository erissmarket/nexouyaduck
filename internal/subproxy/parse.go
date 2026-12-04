package subproxy

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Node is a protocol-agnostic proxy config parsed from a share link or Clash config.
type Node struct {
	Tag      string
	Proto    string // vmess | vless | trojan | shadowsocks | hysteria2 | tuic | socks | http
	Server   string
	Port     int
	Username string // socks / http
	UUID     string
	Password string
	AlterID  int
	Method   string // shadowsocks
	Flow     string
	Security string // tls | reality | "" (none)
	SNI      string
	Insecure bool
	Fp       string
	Pbk      string // reality public key
	Sid      string // reality short id
	Net      string // ws | grpc | tcp | http
	Path     string
	Host     string // ws host header
	SvcName  string // grpc service name
	Raw      string
	PingMs   int64  // measured TCP RTT during pre-filtering
}

var validSSCiphers = map[string]bool{
	"aes-128-gcm":                   true,
	"aes-192-gcm":                   true,
	"aes-256-gcm":                   true,
	"chacha20-ietf-poly1305":        true,
	"xchacha20-ietf-poly1305":       true,
	"2022-blake3-aes-128-gcm":       true,
	"2022-blake3-aes-256-gcm":       true,
	"2022-blake3-chacha20-poly1305": true,
	"aes-128-ctr":                   true,
	"aes-192-ctr":                   true,
	"aes-256-ctr":                   true,
	"aes-128-cfb":                   true,
	"aes-192-cfb":                   true,
	"aes-256-cfb":                   true,
	"chacha20-ietf":                 true,
	"xchacha20":                     true,
	"rc4-md5":                       true,
}

var uuidRegex = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// IsStrictValidForSingBox verifies that a parsed Node will not cause sing-box
// to reject the entire configuration file on startup.
func (n *Node) IsStrictValidForSingBox() bool {
	if n == nil || n.Server == "" || n.Port <= 0 || n.Port > 65535 {
		return false
	}
	if strings.ContainsAny(n.Server, " \t\r\n/?#[]") {
		return false
	}
	lowerSrv := strings.ToLower(n.Server)
	if lowerSrv == "localhost" || lowerSrv == "127.0.0.1" || lowerSrv == "0.0.0.0" || strings.HasPrefix(lowerSrv, "127.") || strings.HasPrefix(lowerSrv, "10.") || strings.HasPrefix(lowerSrv, "192.168.") {
		return false
	}
	switch n.Proto {
	case "vless", "vmess":
		if !uuidRegex.MatchString(n.UUID) {
			return false
		}
	case "tuic":
		if !uuidRegex.MatchString(n.UUID) || n.Password == "" {
			return false
		}
	case "trojan", "hysteria2":
		if n.Password == "" {
			return false
		}
	case "shadowsocks":
		if !validSSCiphers[strings.ToLower(n.Method)] || n.Password == "" {
			return false
		}
	case "socks", "http":
		// valid
	default:
		return false
	}

	if n.Security == "reality" {
		if len(n.Pbk) < 20 || len(n.Sid) > 16 {
			return false
		}
		if len(n.Sid)%2 != 0 {
			// pad odd-length hex short_id so sing-box doesn't complain
			n.Sid = "0" + n.Sid
		}
		if _, err := hex.DecodeString(n.Sid); err != nil {
			return false
		}
	}
	return true
}

func qget(q url.Values, keys ...string) string {
	for _, k := range keys {
		if v := q.Get(k); v != "" {
			return v
		}
	}
	return ""
}

// ParseLink parses one share link (vmess/vless/trojan/ss/hysteria2/hy2/tuic/socks5/http).
func ParseLink(link string) (*Node, error) {
	link = strings.TrimSpace(link)
	if link == "" || strings.HasPrefix(link, "//") || strings.HasPrefix(link, "#") {
		return nil, fmt.Errorf("empty")
	}
	switch {
	case strings.HasPrefix(link, "vmess://"):
		return parseVmess(link)
	case strings.HasPrefix(link, "vless://"):
		return parseVLESS(link)
	case strings.HasPrefix(link, "trojan://"):
		return parseTrojan(link)
	case strings.HasPrefix(link, "ss://"):
		return parseSS(link)
	case strings.HasPrefix(link, "hysteria2://"), strings.HasPrefix(link, "hy2://"):
		return parseHysteria2(link)
	case strings.HasPrefix(link, "tuic://"):
		return parseTuic(link)
	case strings.HasPrefix(link, "socks5://"), strings.HasPrefix(link, "socks5h://"), strings.HasPrefix(link, "socks://"):
		return parseSocksOrHTTP(link, "socks")
	case strings.HasPrefix(link, "http://"), strings.HasPrefix(link, "https://"):
		u, err := url.Parse(link)
		if err != nil || (u.Path != "" && u.Path != "/") {
			return nil, fmt.Errorf("not a proxy link")
		}
		return parseSocksOrHTTP(link, "http")
	}
	return nil, fmt.Errorf("unsupported scheme")
}

func parseSocksOrHTTP(link, proto string) (*Node, error) {
	norm := link
	if strings.HasPrefix(norm, "socks5h://") {
		norm = "socks5://" + strings.TrimPrefix(norm, "socks5h://")
	} else if strings.HasPrefix(norm, "socks://") {
		norm = "socks5://" + strings.TrimPrefix(norm, "socks://")
	}
	u, err := url.Parse(norm)
	if err != nil {
		return nil, err
	}
	port, _ := strconv.Atoi(u.Port())
	if port <= 0 || port > 65535 || u.Hostname() == "" {
		return nil, fmt.Errorf("bad %s link", proto)
	}
	n := &Node{
		Proto:  proto,
		Server: u.Hostname(),
		Port:   port,
		Tag:    u.Fragment,
		Raw:    link,
	}
	if u.User != nil {
		n.Username = u.User.Username()
		n.Password, _ = u.User.Password()
	}
	if strings.HasPrefix(link, "https://") {
		n.Security = "tls"
		n.SNI = u.Hostname()
	}
	return n, nil
}

func parseVmess(link string) (*Node, error) {
	payload := strings.TrimPrefix(link, "vmess://")
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		raw, err := enc.DecodeString(pad(payload))
		if err != nil {
			raw, err = enc.DecodeString(strings.TrimSpace(payload))
		}
		if err == nil && strings.HasPrefix(strings.TrimSpace(string(raw)), "{") {
			var j map[string]any
			if err := json.Unmarshal(raw, &j); err != nil {
				return nil, err
			}
			port, _ := strconv.Atoi(jstr(j, "port"))
			n := &Node{
				Proto:   "vmess",
				Server:  strings.TrimSpace(jstr(j, "add")),
				Port:    port,
				UUID:    strings.TrimSpace(jstr(j, "id")),
				AlterID: num(j["aid"], j["alterId"]),
				Net:     strings.ToLower(strings.TrimSpace(jstr(j, "net"))),
				Path:    jstr(j, "path"),
				Host:    jstr(j, "host"),
				SNI:     jstr(j, "sni"),
				Fp:      jstr(j, "fp"),
				SvcName: jstr(j, "serviceName"),
				Raw:     link,
			}
			if n.Net == "" {
				n.Net = "tcp"
			}
			if strings.EqualFold(jstr(j, "tls"), "tls") || n.SNI != "" || n.Port == 443 {
				n.Security = "tls"
			}
			if n.Tag = jstr(j, "ps"); n.Tag == "" {
				n.Tag = n.Server
			}
			if n.Port > 0 && n.Server != "" && n.UUID != "" {
				return n, nil
			}
			return nil, fmt.Errorf("bad vmess json")
		}
	}
	u, err := url.Parse(link)
	if err != nil {
		return nil, err
	}
	port, _ := strconv.Atoi(u.Port())
	if port == 0 || u.Hostname() == "" || u.User == nil {
		return nil, fmt.Errorf("bad vmess url")
	}
	q := u.Query()
	n := &Node{Proto: "vmess", Server: u.Hostname(), Port: port, UUID: u.User.Username(),
		Net: qget(q, "type", "net"), Path: q.Get("path"), Host: q.Get("host"),
		SNI: qget(q, "sni", "peer"), Raw: link, Tag: u.Fragment}
	if n.Net == "" {
		n.Net = "tcp"
	}
	if q.Get("security") == "tls" || port == 443 {
		n.Security = "tls"
	}
	return n, nil
}

func parseVLESS(link string) (*Node, error) {
	u, err := url.Parse(link)
	if err != nil {
		return nil, err
	}
	port, _ := strconv.Atoi(u.Port())
	if port == 0 || u.Hostname() == "" || u.User == nil {
		return nil, fmt.Errorf("bad vless")
	}
	q := u.Query()
	n := &Node{
		Proto: "vless", Server: u.Hostname(), Port: port, UUID: u.User.Username(),
		Flow: q.Get("flow"), SNI: qget(q, "sni", "peer"),
		Fp: q.Get("fp"), Pbk: q.Get("pbk"), Sid: q.Get("sid"),
		Net: strings.ToLower(qget(q, "type")), Path: q.Get("path"), Host: q.Get("host"),
		SvcName: qget(q, "serviceName", "GrpcServiceName"), Raw: link, Tag: u.Fragment,
	}
	switch strings.ToLower(q.Get("security")) {
	case "reality":
		n.Security = "reality"
	case "tls", "xtls":
		n.Security = "tls"
	}
	if n.Net == "" {
		n.Net = "tcp"
	}
	n.Insecure = q.Get("allowInsecure") == "1" || q.Get("insecure") == "1"
	return n, nil
}

func parseTrojan(link string) (*Node, error) {
	u, err := url.Parse(link)
	if err != nil {
		return nil, err
	}
	port, _ := strconv.Atoi(u.Port())
	if port == 0 || u.Hostname() == "" || u.User == nil {
		return nil, fmt.Errorf("bad trojan")
	}
	q := u.Query()
	n := &Node{
		Proto: "trojan", Server: u.Hostname(), Port: port,
		Password: u.User.Username(), Security: "tls", SNI: qget(q, "sni", "peer"),
		Net: strings.ToLower(qget(q, "type")), Path: q.Get("path"), Host: q.Get("host"),
		SvcName: q.Get("serviceName"), Raw: link, Tag: u.Fragment,
		Fp: q.Get("fp"), Insecure: q.Get("allowInsecure") == "1" || q.Get("insecure") == "1",
	}
	if strings.EqualFold(q.Get("security"), "reality") {
		n.Security = "reality"
		n.Pbk = q.Get("pbk")
		n.Sid = q.Get("sid")
	}
	if n.Net == "" {
		n.Net = "tcp"
	}
	return n, nil
}

func parseSS(link string) (*Node, error) {
	body := strings.TrimPrefix(link, "ss://")
	frag := ""
	if i := strings.Index(body, "#"); i >= 0 {
		frag = body[i+1:]
		body = body[:i]
	}
	if i := strings.Index(body, "?"); i >= 0 {
		body = body[:i]
	}
	frag, _ = url.QueryUnescape(frag)
	var method, pass, host string
	port := 0
	if at := strings.LastIndex(body, "@"); at >= 0 {
		userPart, hostPart := body[:at], body[at+1:]
		decoded := userPart
		if raw, err := base64.StdEncoding.DecodeString(pad(userPart)); err == nil {
			decoded = string(raw)
		} else if raw, err := base64.RawURLEncoding.DecodeString(userPart); err == nil {
			decoded = string(raw)
		} else if unesc, err := url.QueryUnescape(userPart); err == nil {
			decoded = unesc
		}
		if i := strings.Index(decoded, ":"); i >= 0 {
			method, pass = decoded[:i], decoded[i+1:]
		}
		host = hostPart
	} else if raw, err := base64.StdEncoding.DecodeString(pad(body)); err == nil {
		s := string(raw)
		if i := strings.Index(s, ":"); i >= 0 {
			if j := strings.LastIndex(s, "@"); j > i {
				method, pass = s[:i], s[i+1:j]
				host = s[j+1:]
			}
		}
	} else {
		return nil, fmt.Errorf("bad ss")
	}
	if i := strings.LastIndex(host, ":"); i >= 0 {
		port, _ = strconv.Atoi(host[i+1:])
		host = host[:i]
	}
	method = strings.ToLower(strings.TrimSpace(method))
	if method == "" || pass == "" || host == "" || port == 0 {
		return nil, fmt.Errorf("bad ss fields")
	}
	return &Node{Proto: "shadowsocks", Server: host, Port: port, Method: method, Password: pass, Tag: frag, Raw: link}, nil
}

func parseHysteria2(link string) (*Node, error) {
	u, err := url.Parse(strings.Replace(link, "hy2://", "hysteria2://", 1))
	if err != nil {
		return nil, err
	}
	port, _ := strconv.Atoi(u.Port())
	if port == 0 || u.Hostname() == "" {
		return nil, fmt.Errorf("bad hysteria2")
	}
	q := u.Query()
	pass := ""
	if u.User != nil {
		pass = u.User.Username()
		if p, ok := u.User.Password(); ok {
			pass = pass + ":" + p
		}
	}
	if pass == "" {
		pass = qget(q, "password", "auth")
	}
	return &Node{Proto: "hysteria2", Server: u.Hostname(), Port: port, Password: pass,
		Security: "tls", SNI: qget(q, "sni", "peer"),
		Insecure: q.Get("insecure") == "1" || q.Get("allowInsecure") == "1",
		Tag:      u.Fragment, Raw: link}, nil
}

func parseTuic(link string) (*Node, error) {
	u, err := url.Parse(link)
	if err != nil {
		return nil, err
	}
	port, _ := strconv.Atoi(u.Port())
	if port == 0 || u.Hostname() == "" || u.User == nil {
		return nil, fmt.Errorf("bad tuic")
	}
	q := u.Query()
	pass, _ := u.User.Password()
	return &Node{Proto: "tuic", Server: u.Hostname(), Port: port, UUID: u.User.Username(),
		Password: pass, Security: "tls", SNI: qget(q, "sni", "peer"),
		Insecure: q.Get("insecure") == "1" || q.Get("allow_insecure") == "1",
		Tag:      u.Fragment, Raw: link}, nil
}

func jstr(m map[string]any, k string) string {
	switch v := m[k].(type) {
	case string:
		return v
	case float64:
		if v == float64(int64(v)) {
			return strconv.Itoa(int(v))
		}
	}
	return ""
}

func num(v ...any) int {
	for _, x := range v {
		switch n := x.(type) {
		case float64:
			return int(n)
		case string:
			i, _ := strconv.Atoi(n)
			return i
		}
	}
	return 0
}

func pad(s string) string {
	s = strings.TrimSpace(strings.NewReplacer("\n", "", "\r", "", " ", "").Replace(s))
	if m := len(s) % 4; m != 0 {
		s += strings.Repeat("=", 4-m)
	}
	return s
}

var clashKVRe = regexp.MustCompile(`([a-zA-Z0-9_-]+)\s*:\s*("[^"]*"|'[^']*'|[^,{}\[\]]+)`)

func parseClashInlineLine(line string) (*Node, error) {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "-") || !strings.Contains(line, "{") || !strings.Contains(line, "type:") {
		return nil, fmt.Errorf("not clash inline")
	}
	matches := clashKVRe.FindAllStringSubmatch(line, -1)
	if len(matches) == 0 {
		return nil, fmt.Errorf("no kv")
	}
	kv := make(map[string]string, len(matches))
	for _, m := range matches {
		k := strings.ToLower(strings.TrimSpace(m[1]))
		v := strings.Trim(strings.TrimSpace(m[2]), `"'`)
		if _, exists := kv[k]; !exists {
			kv[k] = v
		}
	}
	typ := strings.ToLower(kv["type"])
	server := kv["server"]
	port, _ := strconv.Atoi(kv["port"])
	if server == "" || port <= 0 {
		return nil, fmt.Errorf("missing server/port")
	}
	n := &Node{
		Tag:      kv["name"],
		Server:   server,
		Port:     port,
		UUID:     kv["uuid"],
		Password: kv["password"],
		Method:   strings.ToLower(kv["cipher"]),
		SNI:      kv["servername"],
		Net:      strings.ToLower(kv["network"]),
		Path:     kv["path"],
		Flow:     kv["flow"],
		Fp:       kv["client-fingerprint"],
		Pbk:      kv["public-key"],
		Sid:      kv["short-id"],
		Insecure: kv["skip-cert-verify"] == "true",
		Raw:      line,
	}
	if n.SNI == "" {
		n.SNI = kv["sni"]
	}
	if n.Net == "" {
		n.Net = "tcp"
	}
	if kv["tls"] == "true" || port == 443 {
		n.Security = "tls"
	}
	if n.Pbk != "" {
		n.Security = "reality"
	}
	switch typ {
	case "vless", "vmess", "trojan", "hysteria2", "tuic":
		n.Proto = typ
	case "ss", "shadowsocks":
		n.Proto = "shadowsocks"
	case "socks5":
		n.Proto = "socks"
		n.Username = kv["username"]
	case "http":
		n.Proto = "http"
		n.Username = kv["username"]
	default:
		return nil, fmt.Errorf("unsupported clash type: %s", typ)
	}
	return n, nil
}

// ParseSubText parses a subscription payload: plain link list, Clash YAML, or base64 blob.
func ParseSubText(text string) []*Node {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")

	var clashNodes []*Node
	for _, l := range lines {
		if n, err := parseClashInlineLine(l); err == nil && n != nil {
			clashNodes = append(clashNodes, n)
		}
	}
	if len(clashNodes) > 0 {
		return clashNodes
	}

	var expanded []string
	for _, l := range lines {
		expanded = append(expanded, strings.Fields(l)...)
	}
	for _, l := range expanded {
		if strings.Contains(l, "://") {
			return parseLinkLines(expanded)
		}
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if raw, err := enc.DecodeString(pad(text)); err == nil {
			if res := parseDecodedBlob(string(raw)); len(res) > 0 {
				return res
			}
		}
		if raw, err := enc.DecodeString(text); err == nil {
			if res := parseDecodedBlob(string(raw)); len(res) > 0 {
				return res
			}
		}
	}
	return nil
}

func parseDecodedBlob(decoded string) []*Node {
	decoded = strings.TrimSpace(decoded)
	if decoded == "" || !strings.Contains(decoded, "://") {
		return nil
	}
	var expanded []string
	for _, l := range strings.Split(decoded, "\n") {
		expanded = append(expanded, strings.Fields(l)...)
	}
	return parseLinkLines(expanded)
}

func parseLinkLines(lines []string) []*Node {
	var nodes []*Node
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") || strings.HasPrefix(l, "//") {
			continue
		}
		if n, err := ParseLink(l); err == nil && n != nil {
			nodes = append(nodes, n)
		}
	}
	return nodes
}

// ParseDirectProxyList parses raw IP:PORT or scheme://IP:PORT lists into full proxy URLs.
func ParseDirectProxyList(text string, defaultScheme string) []string {
	if defaultScheme == "" {
		defaultScheme = "socks5"
	}
	var out []string
	seen := make(map[string]bool)
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
			continue
		}
		for _, token := range strings.Fields(line) {
			u := token
			if !strings.Contains(u, "://") {
				host, portStr, err := net.SplitHostPort(u)
				if err != nil || host == "" || portStr == "" {
					continue
				}
				port, err := strconv.Atoi(portStr)
				if err != nil || port <= 0 || port > 65535 {
					continue
				}
				u = fmt.Sprintf("%s://%s:%d", defaultScheme, host, port)
			} else {
				parsed, err := url.Parse(u)
				if err != nil || parsed.Hostname() == "" || parsed.Port() == "" {
					continue
				}
				scheme := strings.ToLower(parsed.Scheme)
				if scheme != "socks5" && scheme != "socks5h" && scheme != "socks4" && scheme != "http" && scheme != "https" {
					continue
				}
			}
			if !seen[u] {
				seen[u] = true
				out = append(out, u)
			}
		}
	}
	return out
}
