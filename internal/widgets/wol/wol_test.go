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
			{IP: "192.168.0.33", MAC: "dc:71:44:aa:bb:cc", Name: "Pixel-7", Vendor: "Samsung", Typ: "smartphone", Icon: "📱"},
			{IP: "192.168.0.21", MAC: "dc:a6:32:11:22:33", Name: "kellerpi", Typ: "raspberry", Icon: "🍓"},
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
	fromScan := url.Values{"name": {"Pixel-7"}, "icon": {"📱"}, "mac": {"DC:71:44:AA:BB:CC"}, "ip": {"192.168.0.33"}, "port": {"9"}}
	if code, _ := do("POST", "/w/1/wol", fromScan); code != 200 {
		t.Fatalf("Hinzufügen: %d", code)
	}
	_, body = do("GET", "/w/1", nil)
	contains(t, body, "Pixel-7", "📱", "/w/1/wol/1/wake")
	if strings.Contains(body, "kellerpi") {
		t.Error("nur Angehörtes soll auf der Kachel stehen")
	}

	// Beim zweiten Scan ist es als „dabei“ erkennbar.
	_, body = do("POST", "/w/1/wol/scan", nil)
	contains(t, body, "✓ dabei")

	// Bearbeiten und Löschen.
	if code, _ := do("PUT", "/w/1/wol/1", url.Values{"name": {"Handy"}, "mac": {"dc:71:44:aa:bb:cc"}, "port": {"7"}}); code != 200 {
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
		{"name": {"Pi"}, "mac": {"dc:a6:32:11:22:33"}, "port": {"70000"}},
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
	// Dieselbe MAC noch einmal – die Datenbank würde es ohnehin ablehnen.
	code, body := do("POST", "/w/1/wol", url.Values{"name": {"Zwilling"}, "mac": {"DC:A6:32:11:22:33"}})
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("doppelte MAC: %d", code)
	}
	contains(t, body, "schon in der Liste")
}

func TestWecken(t *testing.T) {
	widget, do := newApp(t)
	var gerufen [3]any
	widget.wecken = func(mac net.HardwareAddr, ip string, port int) ([]string, error) {
		gerufen = [3]any{mac.String(), ip, port}
		return sendeZiele(ip, port), nil
	}
	form := url.Values{"name": {"Arbeitszimmer"}, "mac": {"AA:BB:CC:DD:EE:FF"}, "ip": {"192.168.0.40"}, "port": {"9"}}
	if code, _ := do("POST", "/w/1/wol", form); code != 200 {
		t.Fatalf("Anlegen: %d", code)
	}
	code, body := do("POST", "/w/1/wol/1/wake", nil)
	if code != 200 {
		t.Fatalf("Wecken: %d", code)
	}
	contains(t, body, "Weckruf an „Arbeitszimmer“", "255.255.255.255:9", "192.168.0.255:9")
	if gerufen[0] != "aa:bb:cc:dd:ee:ff" || gerufen[1] != "192.168.0.40" || gerufen[2] != 9 {
		t.Errorf("wecken bekam %v", gerufen)
	}

	widget.wecken = func(net.HardwareAddr, string, int) ([]string, error) {
		return nil, errors.New("Netz weg")
	}
	_, body = do("POST", "/w/1/wol/1/wake", nil)
	contains(t, body, "konnte nicht gesendet werden")
}

func TestStatuspunkt(t *testing.T) {
	widget, do := newApp(t)
	widget.laeuft = func(string) bool { return true }
	if code, _ := do("POST", "/w/1/wol", url.Values{"name": {"Pi"}, "mac": {"dc:a6:32:11:22:33"}}); code != 200 {
		t.Fatalf("Anlegen: %d", code)
	}
	_, body := do("GET", "/w/1/wol/1/status", nil)
	contains(t, body, `dot up`)
	widget.laeuft = func(string) bool { return false }
	_, body = do("GET", "/w/1/wol/1/status", nil)
	contains(t, body, `dot down`)
}

func TestFremdeGeräte(t *testing.T) {
	widget, do := newApp(t)
	widget.scannen = func(context.Context) ([]Fund, error) { return nil, nil }
	// Gerät 1 gehört zur Instanz von Benutzer 2.
	if _, err := widget.db.Exec(
		"INSERT INTO wol_devices (id, instance_id, name, icon, mac, ip, port, sort) VALUES (1, 2, 'fremd', '', '02:00:00:00:00:01', '', 9, 1)"); err != nil {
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
	ziele := sendeZiele("192.168.0.40", 9)
	if len(ziele) != 2 || ziele[0] != "255.255.255.255:9" || ziele[1] != "192.168.0.255:9" {
		t.Errorf("ziele: %v", ziele)
	}
	if ziele := sendeZiele("", 7); len(ziele) != 1 || ziele[0] != "255.255.255.255:7" {
		t.Errorf("ohne IP: %v", ziele)
	}
	if ziele := sendeZiele("fe80::1", 9); len(ziele) != 1 {
		t.Errorf("IPv6-Adresse soll nur den allgemeinen Broadcast liefern: %v", ziele)
	}
}
