package wol

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"homecloud/internal/auth"
	"homecloud/internal/dashboard"
	"homecloud/internal/store"

	"golang.org/x/net/dns/dnsmessage"
)

// newApp liefert das Widget (zum Austauschen der Netzfunktionen) und eine
// Funktion, die Anfragen als Benutzer 1 stellt. Seine Instanz ist 1, die von
// Benutzer 2 ist 2; die Datenbanken beginnen leer.
func newApp(t *testing.T) (*Widget, func(method, path string, form url.Values) (int, string)) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec("INSERT INTO users (id, name, password_hash) VALUES (1, 'max', ''), (2, 'eva', '')"); err != nil {
		t.Fatal(err)
	}
	dash := dashboard.New(db)
	widget, err := New(db, dash)
	if err != nil {
		t.Fatal(err)
	}
	dash.Register(widget)
	for _, user := range []int64{1, 2} {
		if err := dash.AddDefaults(t.Context(), user, "homepi"); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	dash.Routes(mux)
	do := func(method, path string, form url.Values) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req = req.WithContext(auth.WithUser(req.Context(), auth.User{ID: 1}))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	return widget, do
}

func contains(t *testing.T, body string, want ...string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(body, s) {
			t.Errorf("%q fehlt in:\n%s", s, body)
		}
	}
}

func TestScanUndHinzufügen(t *testing.T) {
	widget, do := newApp(t)
	widget.scannen = func(context.Context) ([]Fund, error) {
		return []Fund{
			{IP: "192.168.0.33", MAC: "dc:71:44:aa:bb:cc", Name: "Pixel-7", Vendor: "Samsung", Typ: "smartphone", Icon: "smartphone"},
			{IP: "192.168.0.21", MAC: "dc:a6:32:11:22:33", Name: "kellerpi", Typ: "raspberry", Icon: "raspberrypi"},
		}, nil
	}
	if _, body := do("GET", "/w/1", nil); !strings.Contains(body, "Noch keine Geräte") {
		t.Fatalf("leere Kachel sieht so aus:\n%s", body)
	}

	code, body := do("POST", "/w/1/wol/scan", nil)
	if code != 200 {
		t.Fatalf("Scan: %d", code)
	}
	contains(t, body, "Pixel-7", "kellerpi", "dc:71:44:aa:bb:cc", "Samsung · Smartphone", "Raspberry Pi", "Hinzufügen")

	// Das Formular eines Scan-Treffers legt das Gerät an.
	fromScan := url.Values{"name": {"Pixel-7"}, "icon": {"smartphone"}, "mac": {"DC:71:44:AA:BB:CC"}, "ip": {"192.168.0.33"}}
	if code, _ := do("POST", "/w/1/wol", fromScan); code != 200 {
		t.Fatalf("Hinzufügen: %d", code)
	}
	_, body = do("GET", "/w/1", nil)
	contains(t, body, "Pixel-7", "#wol-smartphone", "/w/1/wol/1/wake")
	if strings.Contains(body, "kellerpi") {
		t.Error("nur Angehörtes soll auf der Kachel stehen")
	}

	// Beim zweiten Scan ist es als „dabei“ erkennbar.
	_, body = do("POST", "/w/1/wol/scan", nil)
	contains(t, body, "✓ dabei")

	// Bearbeiten und Löschen.
	if code, _ := do("PUT", "/w/1/wol/1", url.Values{"name": {"Handy"}, "mac": {"dc:71:44:aa:bb:cc"}}); code != 200 {
		t.Fatalf("Ändern: %d", code)
	}
	_, body = do("GET", "/w/1", nil)
	contains(t, body, "Handy")
	if code, _ := do("DELETE", "/w/1/wol/1", nil); code != 200 {
		t.Fatalf("Löschen: %d", code)
	}
	_, body = do("GET", "/w/1", nil)
	contains(t, body, "Noch keine Geräte")
}

func TestValidierung(t *testing.T) {
	_, do := newApp(t)
	gut := url.Values{"name": {"Pi"}, "mac": {"dc:a6:32:11:22:33"}}
	for _, kaputt := range []url.Values{
		{"name": {""}, "mac": {"dc:a6:32:11:22:33"}},
		{"name": {"Pi"}, "mac": {"irgendwas"}},
		{"name": {"Pi"}, "mac": {"dc-a6-32"}}, // zu kurz für Ethernet
		{"name": {"Pi"}, "mac": {"dc:a6:32:11:22:33"}, "ip": {"192.168.0.999"}},
	} {
		code, body := do("POST", "/w/1/wol", kaputt)
		if code != http.StatusUnprocessableEntity {
			t.Errorf("%v: %d", kaputt, code)
		}
		contains(t, body, `class="error"`)
	}
	if code, _ := do("POST", "/w/1/wol", gut); code != 200 {
		t.Fatalf("saubere Eingabe: %d", code)
	}
	// Ohne Namen dient die IP als Name.
	if code, _ := do("POST", "/w/1/wol", url.Values{"mac": {"dc:a6:32:44:55:66"}, "ip": {"192.168.0.66"}}); code != 200 {
		t.Fatalf("nameleer mit IP: %d", code)
	}
	_, body := do("GET", "/w/1", nil)
	contains(t, body, "192.168.0.66")
	// Dieselbe MAC noch einmal – die Datenbank würde es ohnehin ablehnen.
	code, body := do("POST", "/w/1/wol", url.Values{"name": {"Zwilling"}, "mac": {"DC:A6:32:11:22:33"}})
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("doppelte MAC: %d", code)
	}
	contains(t, body, "schon in der Liste")
}

func TestWecken(t *testing.T) {
	widget, do := newApp(t)
	var gerufen [2]any
	widget.wecken = func(mac net.HardwareAddr, ip string) ([]string, error) {
		gerufen = [2]any{mac.String(), ip}
		return sendeZiele(ip), nil
	}
	form := url.Values{"name": {"Arbeitszimmer"}, "mac": {"AA:BB:CC:DD:EE:FF"}, "ip": {"192.168.0.40"}}
	if code, _ := do("POST", "/w/1/wol", form); code != 200 {
		t.Fatalf("Anlegen: %d", code)
	}
	code, body := do("POST", "/w/1/wol/1/wake", nil)
	if code != 200 {
		t.Fatalf("Wecken: %d", code)
	}
	contains(t, body, "Weckruf an „Arbeitszimmer“", "255.255.255.255:9", "192.168.0.255:9")
	if gerufen[0] != "aa:bb:cc:dd:ee:ff" || gerufen[1] != "192.168.0.40" {
		t.Errorf("wecken bekam %v", gerufen)
	}

	widget.wecken = func(net.HardwareAddr, string) ([]string, error) {
		return nil, errors.New("Netz weg")
	}
	_, body = do("POST", "/w/1/wol/1/wake", nil)
	contains(t, body, "konnte nicht gesendet werden")
}

func TestStatuspunkt(t *testing.T) {
	widget, do := newApp(t)
	widget.laeuft = func(string, string) bool { return true }
	if code, _ := do("POST", "/w/1/wol", url.Values{"name": {"Pi"}, "mac": {"dc:a6:32:11:22:33"}}); code != 200 {
		t.Fatalf("Anlegen: %d", code)
	}
	_, body := do("GET", "/w/1/wol/1/status", nil)
	contains(t, body, `dot up`)
	widget.laeuft = func(string, string) bool { return false }
	_, body = do("GET", "/w/1/wol/1/status", nil)
	contains(t, body, `dot down`)
}

func TestFremdeGeräte(t *testing.T) {
	widget, do := newApp(t)
	widget.scannen = func(context.Context) ([]Fund, error) { return nil, nil }
	// Gerät 1 gehört zur Instanz von Benutzer 2.
	if _, err := widget.db.Exec(
		"INSERT INTO wol_devices (id, instance_id, name, icon, mac, ip, sort) VALUES (1, 2, 'fremd', '', '02:00:00:00:00:01', '', 1)"); err != nil {
		t.Fatal(err)
	}
	for _, req := range [][2]string{
		{"PUT", "/w/1/wol/1"}, {"DELETE", "/w/1/wol/1"}, {"GET", "/w/1/wol/1/status"}, {"POST", "/w/1/wol/1/wake"},
		{"PUT", "/w/2/wol/1"}, {"GET", "/w/2/wol/edit"}, {"POST", "/w/2/wol/scan"}, {"POST", "/w/1/wol/x/wake"},
	} {
		if code, _ := do(req[0], req[1], url.Values{"name": {"x"}, "mac": {"02:00:00:00:00:01"}}); code != http.StatusNotFound {
			t.Errorf("%v: %d, erwartet 404", req, code)
		}
	}
}

func TestAuftellenUndBevorzugen(t *testing.T) {
	einträge := []arpEintrag{
		{IP: "192.168.0.1", MAC: "48:5d:35:5a:1c:d0", Gerät: "enp37s0f0", Fertig: true},
		{IP: "192.168.0.1", MAC: "48:5d:35:5a:1c:d0", Gerät: "vrrp.51", Fertig: true},   // Virtualisierungsdupe
		{IP: "172.17.0.5", MAC: "06:be:dd:b2:f1:c7", Gerät: "veth123456", Fertig: true}, // Container
		{IP: "192.168.192.7", MAC: "b6:1e:76:34:cf:07", Gerät: "ztabcdef", Fertig: true},
		{IP: "192.168.0.117", MAC: "dc:a6:32:71:86:3d", Gerät: "enp37s0f0", Fertig: true},
		{IP: "10.0.0.5", MAC: "dc:a6:32:71:86:3d", Gerät: "docker0", Fertig: true},
		{IP: "192.168.0.9", MAC: "dc:a6:32:71:86:3d", Gerät: "wg0", Fertig: true}, // der Pi hängt auch am VPN
		{IP: "192.168.0.200", MAC: "aa:aa:aa:aa:aa:aa", Gerät: "enp37s0f0"},       // schlafend: nicht bestätigt
	}
	kandidaten, reihen := aufstellen(einträge, map[string]bool{"dc:00:00:00:00:00": true})
	if len(reihen) != 2 || reihen[0] != "48:5d:35:5a:1c:d0" || reihen[1] != "dc:a6:32:71:86:3d" {
		t.Fatalf("Reihen: %v", reihen)
	}
	if len(kandidaten["48:5d:35:5a:1c:d0"]) != 1 {
		t.Errorf("duplizierte Adresse blieb doppelt: %v", kandidaten["48:5d:35:5a:1c:d0"])
	}
	if got := kandidaten["dc:a6:32:71:86:3d"]; len(got) != 2 || got[0] != "192.168.0.117" || got[1] != "192.168.0.9" {
		t.Errorf("zwei Adressen erwartet: %v", got)
	}
	namen := map[string]string{"192.168.0.9": "kellerpi"}
	if ip := bevorzuge(kandidaten["dc:a6:32:71:86:3d"], namen); ip != "192.168.0.9" {
		t.Errorf("benannte Adresse ist vorn: %s", ip)
	}
	if ip := bevorzuge(kandidaten["48:5d:35:5a:1c:d0"], namen); ip != "192.168.0.1" {
		t.Errorf("erste Adresse ohne Namen: %s", ip)
	}
}

func TestStandardroute(t *testing.T) {
	eingabe := `Iface	Destination	Gateway	Flags	Ref	Use	Metric	Mask
lo	00000000	0200A8C0	0003	0	0	0	00000000
ztabc	00000000	0a140001	0003	0	0	50	00000000
enp37s0f0	00000000	0100A8C0	0003	0	0	100	00000000
`
	if gw := leseStandardroute(strings.NewReader(eingabe)); gw.String() != "192.168.0.1" {
		t.Errorf("Gateway: %s", gw)
	}
	if gw := leseStandardroute(strings.NewReader("Iface	Destination	Gateway\n")); gw != nil {
		t.Errorf("ohne Standardroute: %s", gw)
	}
}

func TestVirtuelleGeräte(t *testing.T) {
	for name, want := range map[string]bool{
		"docker0": true, "br-a61bd763648c": true, "veth12345": true, "virbr0": true,
		"vnet1": true, "vrrp.51": true, "ztrf2vegnr": true, "lxcbr0": true, "flannel.1": true,
		"wlan0": false, "enp37s0f0": false, "wg0": false, "br0": false, "eth0": false,
	} {
		if got := virtuellesGerät(name); got != want {
			t.Errorf("%s: %v, erwartet %v", name, got, want)
		}
	}
}

func TestParseARP(t *testing.T) {
	eingabe := `IP address       HW type     Flags       HW address            Mask     Device
192.168.0.1      0x1         0x2         dc:71:44:11:22:33     *         eth0
192.168.0.7      0x1         0x0         AA:BB:CC:DD:EE:FF     *         wlan0
192.168.0.99     0x1         0x0         00:00:00:00:00:00     *         wlan0
224.0.0.251      0x1         0x0         01:00:5e:00:00:fb     *         wlan0
255.255.255.255  0x1         0x0         ff:ff:ff:ff:ff:ff     *         wlan0
fe80::1          0x0         0x0         00:00:00:00:00:00     0         wlan0
`
	einträge, err := parseARP(strings.NewReader(eingabe))
	if err != nil {
		t.Fatal(err)
	}
	if len(einträge) != 2 {
		t.Fatalf("erwartet 2 Nachbaren, bekam %v", einträge)
	}
	if einträge[1].MAC != "aa:bb:cc:dd:ee:ff" || einträge[1].IP != "192.168.0.7" || einträge[1].Gerät != "wlan0" {
		t.Errorf("zweiter Eintrag: %+v", einträge[1])
	}
	if !einträge[0].Fertig || einträge[1].Fertig {
		t.Errorf("Fertig-Flags: %+v", einträge)
	}
}

func TestGeräteart(t *testing.T) {
	for name, want := range map[string]string{
		"kellerpi":          "raspberry",
		"raspberrypi":       "raspberry",
		"Pi-hole":           "raspberry",
		"Pixel-7":           "smartphone",
		"Lisa-iPad":         "tablet",
		"macbook-von-lisa":  "laptop",
		"desktop-0815":      "desktop",
		"Buerro-PC":         "desktop",
		"fritz.box":         "router",
		"Diskstation-Nas":   "nas",
		"wohnzimmer-tv":     "tv",
		"homeassistant":     "smart",
		"irgendsoeinkasten": "unbekannt",
		"192.168.0.77":      "unbekannt",
		"irgendeinrechner":  "unbekannt",
	} {
		if got := typAus(name, "00:11:22:33:44:55"); got != want {
			t.Errorf("%s: %s, erwartet %s", name, got, want)
		}
	}
	// Ohne Namenshinweis entscheidet die OUI.
	if got := typAus("kasten", "dc:a6:32:11:22:33"); got != "raspberry" {
		t.Errorf("OUI Raspberry: %s", got)
	}
	if got := typAus("kasten", "00:0c:29:11:22:33"); got != "vm" {
		t.Errorf("OUI VMware: %s", got)
	}
	if got := herstellerVon("00:08:9b:11:22:33"); got != "QNAP" {
		t.Errorf("Hersteller QNAP: %q", got)
	}
}

func TestSpurenTypbestimmung(t *testing.T) {
	fälle := []struct {
		name string
		mac  string
		spur spur
		typ  string
	}{
		{"", "dc:a6:32:11:22:33", spur{Gerätetyp: "urn:schemas-upnp-org:device:MediaRenderer:1", Freund: "Wohnzimmer-TV"}, "tv"},
		{"", "dc:a6:32:11:22:33", spur{}, "raspberry"},
		{"", "9c:6b:00:11:22:33", spur{RDP: true}, "desktop"},
		{"", "00:11:32:11:22:33", spur{SMB: true}, "nas"},
		{"", "9c:6b:00:11:22:33", spur{}, "unbekannt"},
		{"", "42:8e:84:4a:db:d1", spur{Freund: "Samsung Galaxy Watch"}, "smartphone"},
	}
	for _, f := range fälle {
		if typ := typBestimmen(f.name, f.mac, f.spur); typ != f.typ {
			t.Errorf("%q %v: Typ %q, erwartet %q", f.name, f.spur, typ, f.typ)
		}
	}
}

func TestIconAuswahl(t *testing.T) {
	fälle := map[string]string{
		"dc:a6:32:11:22:33|raspberry":  "raspberrypi",
		"9c:6b:00:11:22:33|smartphone": "smartphone",
		"48:5d:35:11:22:33|unbekannt":  "avm",
		"9c:6b:00:11:22:33|unbekannt":  "unbekannt",
	}
	for schlüssel, erwartet := range fälle {
		teile := strings.SplitN(schlüssel, "|", 2)
		if got := iconFür(teile[0], teile[1]); got != erwartet {
			t.Errorf("%s: %s, erwartet %s", schlüssel, got, erwartet)
		}
	}
	if !symbolBekannt("raspberrypi") || symbolBekannt("erdbeere") || symbolBekannt("") {
		t.Error("Symbolprüfung fehlt")
	}
}

func TestSortiereFunde(t *testing.T) {
	funde := []Fund{
		{IP: "10.0.0.4", MAC: "aa", Name: "10.0.0.4", Typ: "unbekannt"},
		{IP: "10.0.0.1", MAC: "bb", Name: "fritz.box", Typ: "router"},
		{IP: "10.0.0.3", MAC: "cc", Name: "10.0.0.3", Typ: "desktop"},
		{IP: "10.0.0.2", MAC: "dd", Name: "kellerpi", Typ: "unbekannt"},
	}
	sortiereFunde(funde)
	want := []string{"fritz.box", "kellerpi", "10.0.0.3", "10.0.0.4"}
	for i, w := range want {
		if funde[i].Name != w {
			t.Fatalf("Position %d: %q, erwartet %q (Liste: %v)", i, funde[i].Name, w, funde)
		}
	}
}

func TestLeseMdns(t *testing.T) {
	zeiger, err := dnsmessage.NewName("7.0.168.192.in-addr.arpa.")
	if err != nil {
		t.Fatal(err)
	}
	ziel, err := dnsmessage.NewName("Johas-iPhone.local.")
	if err != nil {
		t.Fatal(err)
	}
	nachricht := dnsmessage.Message{
		Header: dnsmessage.Header{Response: true},
		Answers: []dnsmessage.Resource{{
			Header: dnsmessage.ResourceHeader{Name: zeiger, Class: dnsmessage.ClassINET, Type: dnsmessage.TypePTR},
			Body:   &dnsmessage.PTRResource{PTR: ziel},
		}},
	}
	paket, err := nachricht.Pack()
	if err != nil {
		t.Fatal(err)
	}
	namen := leseMdns(paket)
	if namen[zeigerName("192.168.0.7")] != "Johas-iPhone.local" {
		t.Errorf("ausgelesen: %v", namen)
	}
	// Und mit vorangestellter Frage (manche Antworten liefern sie mit).
	frage := dnsmessage.Message{
		Header:    dnsmessage.Header{Response: true},
		Questions: []dnsmessage.Question{{Name: zeiger, Type: dnsmessage.TypePTR, Class: dnsmessage.ClassINET}},
		Answers:   nachricht.Answers,
	}
	paket, err = frage.Pack()
	if err != nil {
		t.Fatal(err)
	}
	if namen := leseMdns(paket); namen[zeigerName("192.168.0.7")] != "Johas-iPhone.local" {
		t.Errorf("mit Frageabschnitt: %v", namen)
	}
}

func TestGerätebeschreibungNurBeimAntwortenden(t *testing.T) {
	erreicht := make(chan string, 4)
	anbieter := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		erreicht <- r.URL.Path
		rw.Write([]byte("<root><friendlyName>Player</friendlyName></root>"))
	}))
	defer anbieter.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(anbieter.URL, "http://"))
	ip := "127.0.0.1:" + port
	if xml := holeGerätebeschreibung(context.Background(), "http://"+ip+"/description.xml", "127.0.0.1"); !strings.Contains(xml, "Player") {
		t.Errorf("eigenes Gerät: %q", xml)
	}
	// Fremde Adresse, HTTPS und Weiterleitungen bleiben versperrt.
	if xml := holeGerätebeschreibung(context.Background(), "http://"+ip+"/fremd.xml", "192.0.2.9"); xml != "" {
		t.Errorf("fremde Adresse abgerufen: %q", xml)
	}
	if xml := holeGerätebeschreibung(context.Background(), "https://"+ip+"/description.xml", "127.0.0.1"); xml != "" {
		t.Errorf("HTTPS war erlaubt: %q", xml)
	}
	weiterleitung := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		http.Redirect(rw, r, "http://"+ip+"/umgeleitet.xml", http.StatusFound)
	}))
	defer weiterleitung.Close()
	if xml := holeGerätebeschreibung(context.Background(), weiterleitung.URL+"/start.xml", "127.0.0.1"); xml != "" {
		t.Errorf("Weiterleitung gefolgt: %q", xml)
	}
}

func TestMagischesPaketUndZiele(t *testing.T) {
	mac, err := net.ParseMAC("aa:bb:cc:dd:ee:ff")
	if err != nil {
		t.Fatal(err)
	}
	paket := magischesPaket(mac)
	if len(paket) != 102 {
		t.Fatalf("Paketlänge %d", len(paket))
	}
	for i := range paket[:6] {
		if paket[i] != 0xff {
			t.Fatal("Kopf nicht 0xff")
		}
	}
	for i := 6; i < len(paket); i += 6 {
		if string(paket[i:i+6]) != string(mac) {
			t.Fatal("MAC fehlt im Wiederholungsteil")
		}
	}
	ziele := sendeZiele("192.168.0.40")
	if len(ziele) != 2 || ziele[0] != "255.255.255.255:9" || ziele[1] != "192.168.0.255:9" {
		t.Errorf("ziele: %v", ziele)
	}
	if ziele := sendeZiele(""); len(ziele) != 1 || ziele[0] != "255.255.255.255:9" {
		t.Errorf("ohne IP: %v", ziele)
	}
	if ziele := sendeZiele("fe80::1"); len(ziele) != 1 {
		t.Errorf("IPv6-Adresse soll nur den allgemeinen Broadcast liefern: %v", ziele)
	}
}
