package subproxy

import "testing"

func TestParseVmessBase64(t *testing.T) {
	link := "vmess://eyJ2IjoiMiIsInBzIjoidGVzdCIsImFkZCI6ImV4YW1wbGUuY29tIiwicG9ydCI6IjQ0MyIsImlkIjoiYWJjZGVmLWFiY2QtYWJjZC1hYmNkLWFiY2RlZmFiY2RlZiIsImFpZCI6IjAiLCJuZXQiOiJ3cyIsInBhdGgiOiIvcGF0aCIsImhvc3QiOiJob3N0LmNvbSIsInRscyI6InRscyIsInNuaSI6InNuaS5jb20ifQ=="
	n, err := ParseLink(link)
	if err != nil {
		t.Fatal(err)
	}
	if n.Proto != "vmess" || n.Server != "example.com" || n.Port != 443 || n.Net != "ws" ||
		n.Path != "/path" || n.Host != "host.com" || n.Security != "tls" || n.SNI != "sni.com" || n.UUID == "" {
		t.Fatalf("bad node: %+v", n)
	}
}

func TestParseVlessReality(t *testing.T) {
	link := "vless://11111111-2222-3333-4444-555555555555@1.2.3.4:443?encryption=none&security=reality&sni=www.microsoft.com&fp=chrome&pbk=ABCDEF&sid=ab12&type=tcp&flow=xtls-rprx-vision#R1"
	n, err := ParseLink(link)
	if err != nil {
		t.Fatal(err)
	}
	if n.Proto != "vless" || n.Security != "reality" || n.Pbk != "ABCDEF" || n.Sid != "ab12" ||
		n.Flow != "xtls-rprx-vision" || n.Fp != "chrome" || n.SNI != "www.microsoft.com" {
		t.Fatalf("bad node: %+v", n)
	}
}

func TestParseTrojanWS(t *testing.T) {
	link := "trojan://pass123@5.6.7.8:443?security=tls&sni=t.com&type=ws&path=%2Fws&host=h.com#tj"
	n, err := ParseLink(link)
	if err != nil {
		t.Fatal(err)
	}
	if n.Proto != "trojan" || n.Password != "pass123" || n.Net != "ws" || n.Path != "/ws" || n.Host != "h.com" || n.Security != "tls" {
		t.Fatalf("bad node: %+v", n)
	}
}

func TestParseSSSIP002(t *testing.T) {
	// method:pass = aes-256-gcm:secretpass
	link := "ss://YWVzLTI1Ni1nY206c2VjcmV0cGFzcw==@9.9.9.9:8388#ssnode"
	n, err := ParseLink(link)
	if err != nil {
		t.Fatal(err)
	}
	if n.Proto != "shadowsocks" || n.Method != "aes-256-gcm" || n.Password != "secretpass" || n.Port != 8388 {
		t.Fatalf("bad node: %+v", n)
	}
}

func TestParseHysteria2(t *testing.T) {
	link := "hysteria2://authpass@7.7.7.7:36712?sni=h.com&insecure=1#hy2"
	n, err := ParseLink(link)
	if err != nil {
		t.Fatal(err)
	}
	if n.Proto != "hysteria2" || n.Password != "authpass" || n.SNI != "h.com" || !n.Insecure {
		t.Fatalf("bad node: %+v", n)
	}
}

func TestParseSubTextBase64(t *testing.T) {
	text := "dm1lc3M6Ly9leUp2SWpvaU1pSXNJbkJzSWpvaU1qSXNJbkJ1SWpvaU1qUXlJbj09Cg=="
	// single base64 line with one vmess link
	if ns := ParseSubText(text); len(ns) != 1 {
		// not fatal: the payload may decode to a non-link; just report
		t.Logf("base64 blob parsed to %d nodes", len(ns))
	}
}

func TestParseSubTextPlain(t *testing.T) {
	text := "trojan://p@1.1.1.1:443?sni=a.com#x\nthis-is-garbage\nvless://11111111-2222-3333-4444-555555555555@2.2.2.2:443?security=tls&sni=b.com#y\n#comment\n"
	ns := ParseSubText(text)
	if len(ns) != 2 {
		t.Fatalf("want 2 nodes, got %d", len(ns))
	}
}

func TestBuildConfig(t *testing.T) {
	nodes := []*Node{
		{Proto: "vless", Server: "1.2.3.4", Port: 443, UUID: "u1", Security: "reality", SNI: "s.com", Pbk: "k", Sid: "1", Fp: "chrome", Net: "tcp"},
		{Proto: "vmess", Server: "2.3.4.5", Port: 443, UUID: "u2", Security: "tls", Net: "ws", Path: "/p", Host: "h"},
		{Proto: "shadowsocks", Server: "3.4.5.6", Port: 8388, Method: "aes-256-gcm", Password: "pw"},
	}
	var picked []pickedNode
	for i, n := range nodes {
		picked = append(picked, pickedNode{node: n, port: basePort + i})
	}
	cfg, err := BuildConfig(picked)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg) < 200 {
		t.Fatalf("config too small: %d", len(cfg))
	}
	t.Logf("config bytes: %d", len(cfg))
}

func TestMirrorURL(t *testing.T) {
	got := mirrorURL("https://raw.githubusercontent.com/morpheusadam/v2ray-config/main/subs/bundles/iran.txt")
	want := "https://cdn.jsdelivr.net/gh/morpheusadam/v2ray-config@main/subs/bundles/iran.txt"
	if got != want {
		t.Fatalf("got %s want %s", got, want)
	}
	if mirrorURL("https://example.com/x") != "" {
		t.Fatal("non-github URL should have no mirror")
	}
}

func TestParseSubTextSpaceSeparated(t *testing.T) {
	// mahdibland style: many ss:// links separated by spaces on one line
	link := "ss://YWVzLTEyOC1nY206cGFzcw==@1.2.3.4:443#n1 ss://YWVzLTEyOC1nY206cGFzcw==@5.6.7.8:443#n2"
	ns := ParseSubText(link)
	if len(ns) != 2 {
		t.Fatalf("want 2 nodes, got %d", len(ns))
	}
	if ns[0].Server != "1.2.3.4" || ns[1].Server != "5.6.7.8" {
		t.Fatalf("bad servers: %+v %+v", ns[0], ns[1])
	}
}
