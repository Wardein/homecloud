// Netz-Sicht des Wake-on-LAN-Widgets: Geräte über die Nachbartabelle finden,
// ihre Art erraten und MAGIC-Pakete versenden.
package wol

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
)

// Fund ist ein Gerät, das der Scan im Netz gesehen hat.
type Fund struct {
	IP     string
	MAC    string
	Name   string // Realm-Name, wenn die Rückwärtssuche etwas hergibt
	Vendor string // Hersteller der Netzwerkkarte, wenn bekannt
	Typ    string // "desktop", "smartphone", ...
	Icon   string
	Dabei  bool // steht schon in der Liste des Benutzers
}

// Anzeige ist der Zusatz hinter dem Namen in der Scanliste.
func (f Fund) Anzeige() string {
	art := artNamen[f.Typ]
	switch {
	case f.Vendor == "":
		return art
	case f.Typ == "unbekannt", strings.Contains(strings.ToLower(f.Vendor), strings.ToLower(art)):
		return f.Vendor // "Raspberry Pi Trading" allein sagt mehr als mit Doppelung
	default:
		return f.Vendor + " · " + art
	}
}

// Symbol ist der Sprite-Schlüssel des Fundes.
func (f Fund) Symbol() string {
	if symbolBekannt(f.Icon) {
		return f.Icon
	}
	return "unbekannt"
}

// NameFeld ist der Name für das Anlege-Formular: ohne echten Fundnamen leer,
// dann übernimmt der Server die IP als Namen.
func (f Fund) NameFeld() string {
	if f.Name == f.IP {
		return ""
	}
	return f.Name
}

// Symbole kommen als Schlüssel aus dem Sprite web/static/wol-icons.svg
// (zwei Teile: Geräteformen von Tabler Icons, Herstellerlogos von Simple
// Icons; erzeugt von tools/wol-icons.py).
var artSymbole = map[string]string{
	"desktop":      "desktop",
	"laptop":       "laptop",
	"smartphone":   "smartphone",
	"tablet":       "tablet",
	"raspberry":    "raspberrypi",
	"nas":          "nas",
	"tv":           "tv",
	"router":       "router",
	"drucker":      "drucker",
	"lautsprecher": "lautsprecher",
	"smart":        "homeassistant",
	"vm":           "vm",
	"unbekannt":    "unbekannt",
}

var artNamen = map[string]string{
	"desktop":      "Desktop-PC",
	"laptop":       "Notebook",
	"smartphone":   "Smartphone",
	"tablet":       "Tablet",
	"raspberry":    "Raspberry Pi",
	"nas":          "NAS",
	"tv":           "Fernseher",
	"router":       "Router",
	"drucker":      "Drucker",
	"lautsprecher": "Lautsprecher",
	"smart":        "Smart Home",
	"vm":           "VM oder Container",
}

// Iconart ist eine Auswahl im Bearbeiten-Formular.
type Iconart struct {
	Schlüssel string
	Name      string
}

var geräteArten = []Iconart{
	{"desktop", "Desktop"},
	{"laptop", "Notebook"},
	{"smartphone", "Smartphone"},
	{"tablet", "Tablet"},
	{"raspberrypi", "Raspberry Pi"},
	{"nas", "NAS / Server"},
	{"tv", "Fernseher"},
	{"router", "Router"},
	{"drucker", "Drucker"},
	{"lautsprecher", "Lautsprecher"},
	{"homeassistant", "Smart Home"},
	{"vm", "VM / Container"},
	{"unbekannt", "Unbekannt"},
}

var herstellerArten = []Iconart{
	{"apple", "Apple"},
	{"samsung", "Samsung"},
	{"google", "Google"},
	{"avm", "AVM (Fritzbox)"},
	{"linux", "Linux"},
	{"docker", "Docker"},
	{"synology", "Synology"},
	{"qnap", "QNAP"},
	{"esphome", "ESPHome"},
}

// symbolBekannt prüft den Schlüssel gegen das Sprite.
func symbolBekannt(schlüssel string) bool {
	if schlüssel == "" {
		return false
	}
	for _, gruppe := range [][]Iconart{geräteArten, herstellerArten} {
		for _, art := range gruppe {
			if art.Schlüssel == schlüssel {
				return true
			}
		}
	}
	return false
}

// hersteller steht hinter einer OUI, also den ersten drei Bytes einer MAC.
type hersteller struct {
	name string
	typ  string // Geräteart, die der Hersteller typisch liefert; leer: unklar
	icon string // Logo im Sprite, wenn es eines gibt
}

// oui ist eine Auswahl häufiger Hersteller. Sie ist bewusst klein: ein
// falscher Label-Stick wäre ärgerlicher als ein unbekanntes Gerät, und der
// Name aus der Rückwärtssuche entscheidet ohnehin zuerst.
var oui = map[string]hersteller{
	"b8:27:eb": {"Raspberry Pi Foundation", "raspberry", "raspberrypi"},
	"dc:a6:32": {"Raspberry Pi Trading", "raspberry", "raspberrypi"},
	"e4:5f:01": {"Raspberry Pi Trading", "raspberry", "raspberrypi"},
	"28:cd:c1": {"Raspberry Pi Trading", "raspberry", "raspberrypi"},
	"d8:3a:dd": {"Embest (Pi 1B)", "raspberry", "raspberrypi"},
	"00:04:0e": {"AVM", "router", "avm"},
	"d4:55:f7": {"AVM", "router", "avm"},
	"48:5d:35": {"AVM", "router", "avm"},
	"f4:12:ef": {"AVM", "smart", "avm"},
	"00:11:32": {"Synology", "nas", "synology"},
	"00:08:9b": {"QNAP", "nas", "qnap"},
	"00:0c:29": {"VMware", "vm", ""},
	"00:50:56": {"VMware", "vm", ""},
	"00:16:3e": {"Xen", "vm", ""},
	"00:12:47": {"Samsung", "", "samsung"},
	"00:1a:8a": {"Samsung", "", "samsung"},
	"00:21:4c": {"Samsung", "", "samsung"},
	"3c:5f:01": {"Samsung", "", "samsung"},
	"dc:71:44": {"Samsung", "", "samsung"},
	"24:0a:64": {"Espressif", "smart", "esphome"},
	"3c:71:bf": {"Espressif", "smart", "esphome"},
	"84:cc:a2": {"Espressif", "smart", "esphome"},
	"a0:20:a6": {"Espressif", "smart", "esphome"},
	"00:1b:21": {"Intel", "", ""},
	"3c:a0:67": {"Intel", "", ""},
	"80:86:96": {"Intel", "", ""},
}

// typNachName erkennt die Geräteart an Namensmustern, leer ohne jeden Hinweis.
func typNachName(name string) string {
	n := strings.ToLower(name)
	felder := strings.FieldsFunc(n, func(r rune) bool {
		return r == '-' || r == '_' || r == '.' || r == ' '
	})
	feld := func(wort string) bool {
		for _, f := range felder {
			if f == wort {
				return true
			}
		}
		return false
	}
	has := func(worte ...string) bool {
		for _, w := range worte {
			if strings.Contains(n, w) {
				return true
			}
		}
		return false
	}
	switch {
	case has("rasp", "pihole"), feld("pi"), strings.HasPrefix(n, "pi-"), strings.HasSuffix(n, "pi"):
		return "raspberry"
	case has("iphone", "ipod", "pixel", "galaxy", "smartphone", "oneplus", "redmi", "vivo", "motorola", "phone", "s21", "s22", "s23", "s24"):
		return "smartphone"
	case has("ipad", "tablet"):
		return "tablet"
	case has("macbook", "thinkpad", "notebook", "laptop", "probook", "elitebook", "surface", "latitude"):
		return "laptop"
	case has("desktop", "tower", "workstation", "gaming", "server"):
		return "desktop"
	case feld("pc"), strings.HasPrefix(n, "pc-"), strings.HasSuffix(n, "-pc"):
		return "desktop"
	case has("nas", "freenas", "qnap", "synology", "diskstation", "openmediavault", "storage"):
		return "nas"
	case has("tv", "bravia", "shield", "kodi", "firetv"):
		return "tv"
	case feld("fritz"), feld("fbox"), has("router"), strings.HasPrefix(n, "fritz.box"):
		return "router"
	case has("print", "drucker", "laserjet", "officejet"):
		return "drucker"
	case has("speaker", "sonos", "homepod", "echo-", "nest-"):
		return "lautsprecher"
	case has("homeassistant", "hassio", "homekit", "homebridge", "zigbee", "mqtt", "esphome", "tasmota", "shelly"):
		return "smart"
	case has("docker", "k3s", "k8s", "vm-", "-vm", "lxc", "proxmox"):
		return "vm"
	}
	return ""
}

// typAus rät die Geräteart aus Name und MAC – die schwächste Stufe, für
// gespeicherte Geräte ohne frische Netzspuren.
func typAus(name, mac string) string {
	if t := typNachName(name); t != "" {
		return t
	}
	if t := typAusOui(mac); t != "" {
		return t
	}
	return "unbekannt"
}

// ouiZu liefert den Hersteller zur MAC-Adressgruppe; leer, wenn die Adresse
// zu kurz oder unbekannt ist.
func ouiZu(mac string) (hersteller, bool) {
	m := strings.ToLower(mac)
	if len(m) < 8 {
		return hersteller{}, false
	}
	h, ok := oui[m[:8]]
	return h, ok
}

func typAusOui(mac string) string {
	if h, ok := ouiZu(mac); ok {
		switch {
		case h.typ != "":
			return h.typ
		case strings.EqualFold(h.name, "apple"):
			return "smartphone" // Apple im Heimnetz ist meist ein Telefon
		}
	}
	return ""
}

// typBestimmen ist die volle Fingerprint-Stufe des Scans: Name, dann die
// Spuren aus mDNS, SSDP und offenen Ports, zuletzt die MAC-Adressgruppe.
// Wie nmap -O lässt sich das ohne Root nicht sagen – Rohe Sockets und
// TCP-Handshake-Merkmale brächten mehr, doch die Dienste unten treffen die
// Heimnetz-Fälle verlässlich genug.
func typBestimmen(name, mac string, spur spur) string {
	if t := typNachName(name); t != "" {
		return t
	}
	if t := typNachName(spur.text()); t != "" {
		return t
	}
	switch typ := strings.ToLower(spur.Gerätetyp); {
	case strings.Contains(typ, ":tv:") || strings.Contains(typ, "casting"):
		return "tv"
	case strings.Contains(typ, "mediarenderer"):
		if strings.Contains(strings.ToLower(spur.Freund), "tv") {
			return "tv"
		}
		return "lautsprecher"
	case strings.Contains(typ, "mediaserver"), strings.Contains(typ, "nas"):
		return "nas"
	case strings.Contains(typ, "internetgateway"), strings.Contains(typ, "wanconnection"):
		return "router"
	case strings.Contains(typ, "light"), strings.Contains(typ, "dimmer"), strings.Contains(typ, "switch"), strings.Contains(typ, "sensor"):
		return "smart"
	}
	switch {
	case spur.RDP: // ferne Schreibtische melden sich so
		return "desktop"
	case spur.SMB:
		if h, ok := ouiZu(mac); ok && h.typ == "nas" {
			return "nas"
		}
		return "desktop"
	}
	if t := typAusOui(mac); t != "" {
		return t
	}
	return "unbekannt"
}

// herstellerVon liefert den Herstellernamen zur OUI, leer wenn unbekannt.
func herstellerVon(mac string) string {
	if h, ok := ouiZu(mac); ok {
		return h.name
	}
	return ""
}

// symbol liefert den Sprite-Schlüssel zur Geräteart.
func symbol(typ string) string {
	if s, ok := artSymbole[typ]; ok {
		return s
	}
	return "unbekannt"
}

// iconFür wählt das Symbol: Geräteart, sonst Herstellerlogo, sonst Fragezeichen.
func iconFür(mac, typ string) string {
	if typ != "unbekannt" {
		return symbol(typ)
	}
	if h, ok := ouiZu(mac); ok && h.icon != "" {
		return h.icon
	}
	return "unbekannt"
}

// arpEintrag ist eine Zeile aus der Nachbartabelle.
type arpEintrag struct {
	IP, MAC, Gerät string
	Fertig         bool // Eintrag ist bestätigt (complete); 0x0 heißt: Antwort ausstehend
}

// arpTabelle liest /proc/net/arp. Dort stehen alle Geräte, die zuletzt im
// Netz unterwegs waren – genau die, die man per Wake on LAN erreichen kann,
// weil ihre MAC dem Rechner noch bekannt ist.
func arpTabelle() ([]arpEintrag, error) {
	f, err := os.Open("/proc/net/arp")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return parseARP(f)
}

func parseARP(quelle io.Reader) ([]arpEintrag, error) {
	var einträge []arpEintrag
	zeilen := bufio.NewScanner(quelle)
	for zeilen.Scan() {
		feld := strings.Fields(zeilen.Text())
		if len(feld) < 6 || feld[0] == "IP" {
			continue // Kopfzeile und alles Kuriose
		}
		ip := net.ParseIP(feld[0])
		mac, err := net.ParseMAC(feld[3])
		if err != nil || ip == nil || ip.To4() == nil || len(mac) != 6 {
			continue // IPv6-Zeilen und unvollständige Nachbaren sind nutzlos
		}
		if mac[0]&0x01 != 0 || feld[5] == "lo" {
			continue // Multi- und Broadcast weckt niemanden
		}
		if allesNull(mac) {
			continue // unvollständige Nachbaren bringen keine MAC
		}
		fertig, err := strconv.ParseUint(feld[2], 0, 32)
		if err != nil {
			continue
		}
		einträge = append(einträge, arpEintrag{
			IP: feld[0], MAC: normalisiert(mac), Gerät: feld[5], Fertig: fertig&0x2 != 0,
		})
	}
	return einträge, zeilen.Err()
}

// eigeneMACs liefert die Adressen aller Netzwerkgeräte dieses Rechners,
// damit er sich nicht selbst in die Wahlliste legt.
func eigeneMACs() map[string]bool {
	eigene := map[string]bool{}
	schnittstellen, err := net.Interfaces()
	if err != nil {
		return eigene
	}
	for _, s := range schnittstellen {
		if s.Flags&net.FlagLoopback != 0 || len(s.HardwareAddr) != 6 {
			continue
		}
		eigene[normalisiert(s.HardwareAddr)] = true
	}
	return eigene
}

// virtuell sind Netzwerkgeräte, hinter denen keine weckbaren Rechner stecken:
// Containerbrücken, Tunnels und dergleichen. Der Filter läuft nur für die
// Scanliste; ob ein gespeichertes Gerät antwortet, prüft laeuft in der
// ganzen Tabelle (MACvlan-Geräte hängen zum Beispiel auf einer Brücke).
var virtuell = []string{"docker", "br-", "veth", "virbr", "vnet", "vrrp", "lxc", "flannel", "cni", "kube", "tap", "zt", "dummy"}

func virtuellesGerät(name string) bool {
	for _, v := range virtuell {
		if strings.HasPrefix(name, v) {
			return true
		}
	}
	return false
}

// scant sucht in der Nachbartabelle von jetzt: eines pro MAC-Adresse, Name
// und Geräteart geraten. Nach drei Sekunden kommen die bisherigen Treffer –
// hängende DNS-Fragen dürfen die Seite nicht aufhalten.
func scant(ctx context.Context) ([]Fund, error) {
	einträge, err := arpTabelle()
	if err != nil {
		return nil, err
	}
	kandidaten, reihen := aufstellen(einträge, eigeneMACs())
	var ipen []string
	for _, mac := range reihen {
		ipen = append(ipen, kandidaten[mac]...)
	}
	var namen map[string]string
	var spuren map[string]spur
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		namen = netzNamen(ctx, ipen)
	}()
	go func() {
		defer wg.Done()
		spuren = spurenSammeln(ctx, ipen)
	}()
	wg.Wait()
	var funde []Fund
	for _, mac := range reihen {
		ip := bevorzuge(kandidaten[mac], namen)
		s := spuren[ip]
		f := Fund{IP: ip, MAC: mac, Name: namen[ip]}
		if f.Name == "" {
			f.Name = s.Freund
		}
		if f.Name == "" {
			f.Name = ip
		}
		f.Vendor = herstellerVon(mac)
		if f.Vendor == "" {
			f.Vendor = s.Hersteller
		}
		f.Typ = typBestimmen(namen[ip], mac, s)
		f.Icon = iconFür(mac, f.Typ)
		funde = append(funde, f)
	}
	sortiereFunde(funde)
	return funde, nil
}

// sortiereFunde stellt die aussagekräftigen Treffer nach vorn: erst die mit
// echtem Namen, dann die mit bekannter Geräteart; Gleichrangige bleiben in
// ihrer bisherigen Reihenfolge.
func sortiereFunde(funde []Fund) {
	rang := func(f Fund) int {
		n := 0
		if f.Name == f.IP {
			n += 2 // kein Name gefunden
		}
		if f.Typ == "" || f.Typ == "unbekannt" {
			n++ // Geräteart geraten
		}
		return n
	}
	sort.SliceStable(funde, func(i, j int) bool { return rang(funde[i]) < rang(funde[j]) })
}

// netzNamen sammelt Gerätenamen aus zwei Richtungen: gewöhnliches DNS
// (beim Standardgateway sitzen meist die Realmen der Router-DHCP-Nutzer) und
// mDNS, wo Telefone und Player mitmachen. DNS-Namen haben Vorrang.
func netzNamen(ctx context.Context, ipen []string) map[string]string {
	var dnsNamen, mdnsNamen1 map[string]string
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		dnsNamen = rückwärts(ctx, ipen)
	}()
	go func() {
		defer wg.Done()
		mdnsNamen1 = mdnsNamen(ctx, ipen)
	}()
	wg.Wait()
	for ip, name := range mdnsNamen1 {
		if dnsNamen[ip] == "" {
			dnsNamen[ip] = name
		}
	}
	return dnsNamen
}

// aufstellen fasst die Nachbartabelle pro MAC-Adresse zusammen: mehrfach
// gemeldete Geräte (etwa über zwei Schnittstellen) werden eins, virtuelle
// Leitungen fallen weg. reihen hält die Reihenfolge der ersten Begegnung.
func aufstellen(einträge []arpEintrag, eigene map[string]bool) (map[string][]string, []string) {
	kandidaten := map[string][]string{}
	var reihen []string
	for _, e := range einträge {
		if eigene[e.MAC] || virtuellesGerät(e.Gerät) || !e.Fertig {
			// nur bestätigte Einträge: unvollständige sind Geräte, die gerade
			// nicht antworten – die Suchliste soll Live-Treffer zeigen
			continue
		}
		if _, schon := kandidaten[e.MAC]; !schon {
			reihen = append(reihen, e.MAC)
		}
		kandidaten[e.MAC] = anhängen(kandidaten[e.MAC], e.IP)
	}
	return kandidaten, reihen
}

func anhängen(liste []string, wert string) []string {
	for _, v := range liste {
		if v == wert {
			return liste
		}
	}
	return append(liste, wert)
}

// bevorzuge nimmt die Adresse, zu der ein Name gefunden wurde – sonst die erste.
func bevorzuge(ipen []string, namen map[string]string) string {
	for _, ip := range ipen {
		if namen[ip] != "" {
			return ip
		}
	}
	return ipen[0]
}

// rückwärts fragt für jede Adresse den Namen ab: beim Standardgateway (dort
// kennt die Fritzbox & Co. die Realmen der eigenen DHCP-Nutzer) und auf dem
// gewöhnlichen Auflösungsweg – beides gleichzeitig, damit ein hängender
// Router den anderen nicht aufhält. Alles läuft nebeneinander; was nach der
// Frist fehlt, bleibt ohne Namen.
func rückwärts(ctx context.Context, ipen []string) map[string]string {
	namen := make(map[string]string, len(ipen))
	if len(ipen) == 0 {
		return namen
	}
	ctx, abbrechen := context.WithTimeout(ctx, 3*time.Second)
	defer abbrechen()
	resolver := auflöser()
	antworten := make(chan Fund, len(ipen))
	var wg sync.WaitGroup
	for _, ip := range ipen {
		wg.Add(1)
		go func(ip string) {
			defer wg.Done()
			teil := make(chan antwort, len(resolver))
			var alle sync.WaitGroup
			for i, r := range resolver {
				alle.Add(1)
				go func(i int, r *net.Resolver) {
					defer alle.Done()
					zeiger, err := r.LookupAddr(ctx, ip)
					if err != nil || len(zeiger) == 0 {
						return
					}
					name := strings.TrimSuffix(zeiger[0], ".")
					if name == "" || strings.Contains(name, ".in-addr.") || strings.Contains(name, ".ip6.") {
						return
					}
					teil <- antwort{priorität: i, name: name}
				}(i, r)
			}
			go func() { alle.Wait(); close(teil) }()
			var bestes *antwort
			for a := range teil {
				if bestes == nil || a.priorität < bestes.priorität {
					kopie := a
					bestes = &kopie
				}
			}
			if bestes != nil {
				antworten <- Fund{IP: ip, Name: bestes.name}
			}
		}(ip)
	}
	go func() { wg.Wait(); close(antworten) }()
	for a := range antworten {
		namen[a.IP] = a.Name
	}
	return namen
}

type antwort struct {
	priorität int // 0: Standardgateway, 1: gewöhnlicher Auflösungsweg
	name      string
}

func auflöser() []*net.Resolver {
	liste := []*net.Resolver{net.DefaultResolver}
	if gw := standardGateway(); gw != nil {
		dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
			var verbinder net.Dialer
			verbinder.Timeout = 2 * time.Second
			return verbinder.DialContext(ctx, "udp", net.JoinHostPort(gw.String(), "53"))
		}
		liste = append([]*net.Resolver{{PreferGo: true, Dial: dial}}, liste...)
	}
	return liste
}

// standardGateway liest die IPv4-Standardroute aus /proc/net/route. Leer,
// wenn es sie nicht gibt – dann bleibt nur der gewöhnliche Auflösungsweg.
func standardGateway() net.IP {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return nil
	}
	defer f.Close()
	return leseStandardroute(f)
}

func leseStandardroute(quelle io.Reader) net.IP {
	zeilen := bufio.NewScanner(quelle)
	for zeilen.Scan() {
		feld := strings.Fields(zeilen.Text())
		if len(feld) < 3 || feld[1] != "00000000" || feld[0] == "lo" || virtuellesGerät(feld[0]) {
			continue // die echte Tür zum Netz, nicht die in den Tunnel
		}
		zahl, err := strconv.ParseUint(feld[2], 16, 32)
		if err != nil {
			continue
		}
		return net.IPv4(byte(zahl), byte(zahl>>8), byte(zahl>>16), byte(zahl>>24))
	}
	return nil
}

// laeuft prüft, ob ein Gerät gerade greifbar ist: ein einzelnes ICMP-Echo an
// die gespeicherte IP (oder die Adresse aus der Nachbartabelle). Schlafen
// Telefone WLAN ein, steht ihre Adresse noch als unvollständig in der
// Nachbartabelle – darauf darf der Statuspunkt nicht grün stehen. Ist Ping
// nicht erlaubt (kein ping_group_range, keine Berechtigung), bleibt die
// Nachbartabelle als grober Maßstab.
func laeuft(mac, ip string) bool {
	fertig, arpIP := nachricht(mac)
	ziel := ip
	if ziel == "" {
		ziel = arpIP
	}
	if ziel == "" {
		return false
	}
	antwortet, versucht := ping(ziel)
	if versucht {
		return antwortet
	}
	return fertig
}

// nachricht sucht die Nachbartabelle nach der MAC: bestätigt gemeldete
// Einträge zählen, unvollständige liefern nur einen Ping-Vorschlag.
func nachricht(mac string) (fertig bool, ip string) {
	einträge, err := arpTabelle()
	if err != nil {
		return false, ""
	}
	for _, e := range einträge {
		if e.MAC != mac {
			continue
		}
		if e.Fertig {
			fertig = true
		}
		if ip == "" {
			ip = e.IP
		}
	}
	return fertig, ip
}

// pingFrist ist knapp: der Statuspunkt soll zügig antworten, auch wenn ein
// Gerät gerade nicht mehr antwortet.
const pingFrist = 1200 * time.Millisecond

// ping schickt ein ICMP-Echo und meldet, ob eine Antwort kam. versucht sagt,
// ob das Ping überhaupt durfte – sonst kann die Aufruferin auf die
// Nachbartabelle zurückfallen. Unprivilegierte ICMP-Sockets (§ ping_group_range)
// machen das ohne Rechte möglich.
func ping(ip string) (antwortet, versucht bool) {
	v4 := net.ParseIP(ip)
	if v4 == nil || v4.To4() == nil {
		return false, false
	}
	socket, err := icmp.ListenPacket("udp4", "0.0.0.0")
	if err != nil {
		return false, false // Ping ist diesem Rechner nicht vergönnt
	}
	defer socket.Close()
	frage := icmp.Message{
		Type: ipv4.ICMPTypeEcho, Code: 0,
		Body: &icmp.Echo{ID: os.Getpid() & 0xffff, Seq: 1, Data: []byte("homecloud")},
	}
	paket, err := frage.Marshal(nil)
	if err != nil {
		return false, false
	}
	_ = socket.SetWriteDeadline(time.Now().Add(pingFrist))
	if _, err := socket.WriteTo(paket, &net.UDPAddr{IP: v4.To4()}); err != nil {
		return false, true
	}
	_ = socket.SetReadDeadline(time.Now().Add(pingFrist))
	puffer := make([]byte, 1500)
	n, _, err := socket.ReadFrom(puffer)
	if err != nil {
		return false, true
	}
	zeiger, err := icmp.ParseMessage(1, puffer[:n])
	if err != nil || zeiger.Type != ipv4.ICMPTypeEchoReply {
		return false, true
	}
	_, ok := zeiger.Body.(*icmp.Echo)
	// Auf unprivilegierten ICMP-Sockets führt der Kernel die Echo-ID selbst
	// (als Port) – ob die Antwort hier ankommt, ist die eigentliche Auskunft.
	return ok, true
}

// normalisiert macht MAC-Adressen vergleichbar und speicherbar.
func normalisiert(mac net.HardwareAddr) string {
	return strings.ToLower(mac.String())
}

// allesNull erkennt die Null-Adresse, die die Nachbartabelle für unerledigte
// Fragen einträgt.
func allesNull(mac net.HardwareAddr) bool {
	for _, b := range mac {
		if b != 0 {
			return false
		}
	}
	return true
}

// magicPort ist der übliche UDP-Port für MAGIC-Pakete (Port 9, „Wake on LAN").
const magicPort = 9

// magischesPaket baut das MAGIC-Paket: sechs Bytes 0xff, dann die MAC
// sechzehnmal.
func magischesPaket(mac net.HardwareAddr) []byte {
	paket := make([]byte, 6+16*6)
	for i := range paket[:6] {
		paket[i] = 0xff
	}
	for i := 0; i < 16; i++ {
		copy(paket[6+i*6:], mac)
	}
	return paket
}

// sendeZiele nennt die Broadcast-Adressen für ein Gerät. 255.255.255.255
// erreicht jedes Netz des Rechners; die Adressgruppe der letzten bekannten
// IPv4 (bei /24 angenommen) ist zielsicherer, wenn der Rechner in mehreren
// Netzen hängt. Der Port ist die Neun, wie es die Sitte will.
func sendeZiele(ip string) []string {
	ziele := []string{fmt.Sprintf("255.255.255.255:%d", magicPort)}
	if v4 := net.ParseIP(ip); v4 != nil {
		if v4 = v4.To4(); v4 != nil {
			gruppe := v4.Mask(net.CIDRMask(24, 32)).To4()
			gruppe[3] = 255
			if z := fmt.Sprintf("%s:%d", gruppe, magicPort); z != ziele[0] {
				ziele = append(ziele, z)
			}
		}
	}
	return ziele
}

// wecken schickt das MAGIC-Paket an alle Broadcast-Ziele und meldet, welche
// davon erreicht wurden. Ging keins durch, kommt der gesammelte Fehler.
// Linux erlaubt Broadcast-Versand ohne SO_BROADCAST; Homecloud setzt den Pi
// (oder ein anderes Linux) als Rechner voraus.
func wecken(mac net.HardwareAddr, ip string) ([]string, error) {
	socket, err := net.ListenPacket("udp", ":0")
	if err != nil {
		return nil, err
	}
	defer socket.Close()
	paket := magischesPaket(mac)
	var gesendet []string
	var fehler error
	for _, ziel := range sendeZiele(ip) {
		addr, err := net.ResolveUDPAddr("udp", ziel)
		if err == nil {
			_, err = socket.WriteTo(paket, addr)
		}
		if err != nil {
			fehler = errors.Join(fehler, fmt.Errorf("%s: %w", ziel, err))
			continue
		}
		gesendet = append(gesendet, ziel)
	}
	if len(gesendet) == 0 {
		return nil, errors.Join(errors.New("MAGIC-Paket nicht gesendet"), fehler)
	}
	return gesendet, nil
}
