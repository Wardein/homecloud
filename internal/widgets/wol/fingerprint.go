// Spuren im Netz: Namen aus mDNS, Gerätebeschreibung aus SSDP, offene Türen
// aus schnellen Portfragen. Alles ohne Root, alles nebeneinander.
package wol

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/net/ipv4"
)

// spur fasst zusammen, was ein Gerät über sich verrät.
type spur struct {
	Freund     string // Anzeigename aus SSDP (friendlyName)
	Hersteller string // Hersteller aus SSDP
	Gerätetyp  string // UPnP-Gerätetyp, z. B. urn:schemas-upnp-org:device:MediaRenderer:1
	SSH        bool
	RDP        bool
	SMB        bool
}

// text hängt alle Textspuren aneinander – Futter für die Namensmuster.
func (s spur) text() string {
	return strings.Join([]string{s.Freund, s.Hersteller, s.Gerätetyp}, " ")
}

// spurenSammeln befragt SSDP und die Ports, jeder Zweig für sich knapp
// befristet; ohne Antworten bleibt die Spur leer.
func spurenSammeln(ctx context.Context, ipen []string) map[string]spur {
	var ssdp map[string]spur
	var offnen map[string][3]bool
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		frist, abbrechen := context.WithTimeout(ctx, 3*time.Second)
		defer abbrechen()
		ssdp = ssdpSpuren(frist)
	}()
	go func() {
		defer wg.Done()
		frist, abbrechen := context.WithTimeout(ctx, 2*time.Second)
		defer abbrechen()
		offnen = hafenOffen(frist, ipen)
	}()
	wg.Wait()
	ergebnis := map[string]spur{}
	for _, ip := range ipen {
		s := ssdp[ip]
		if offen, ok := offnen[ip]; ok {
			s.SSH, s.RDP, s.SMB = offen[0], offen[1], offen[2]
		}
		if s != (spur{}) {
			ergebnis[ip] = s
		}
	}
	return ergebnis
}

// hafenOffen klopft an drei aufschlussreiche Ports: 22 (Rechner mit
// Fernwartung), 3389 (ferne Schreibtische) und 445 (Windows oder NAS).
func hafenOffen(ctx context.Context, ipen []string) map[string][3]bool {
	offnen := map[string][3]bool{}
	var wg sync.WaitGroup
	var schutz sync.Mutex
	for _, ip := range ipen {
		for i, port := range []int{22, 3389, 445} {
			wg.Add(1)
			go func(ip string, i, port int) {
				defer wg.Done()
				var verbinder net.Dialer
				verbinder.Timeout = 900 * time.Millisecond
				verbindung, err := verbinder.DialContext(ctx, "tcp", net.JoinHostPort(ip, strconv.Itoa(port)))
				if err != nil {
					return
				}
				_ = verbindung.Close()
				schutz.Lock()
				set := offnen[ip]
				set[i] = true
				offnen[ip] = set
				schutz.Unlock()
			}(ip, i, port)
		}
	}
	wg.Wait()
	return offnen
}

// ssdpSpuren schickt die Standardfrage „M-SEARCH“ ins Netz und sammelt, was
// antwortet. Viele Geräte nennen sich darin gleich selbst – Fernseher,
// Receiver, Router, Smart-Home-Kram.
func ssdpSpuren(ctx context.Context) map[string]spur {
	funde := map[string]spur{}
	socket, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		return funde
	}
	defer socket.Close()
	frage := "M-SEARCH * HTTP/1.1\r\n" +
		"HOST: 239.255.255.250:1900\r\n" +
		"MAN: \"ssdp:discover\"\r\n" +
		"MX: 1\r\n" +
		"ST: ssdp:all\r\n\r\n"
	for _, ziel := range []string{"239.255.255.250:1900", "255.255.255.255:1900"} {
		if addr, err := net.ResolveUDPAddr("udp", ziel); err == nil {
			_, _ = socket.WriteTo([]byte(frage), addr)
		}
	}
	frist := time.Now().Add(3 * time.Second)
	if fristAusCtx, ok := ctx.Deadline(); ok {
		frist = fristAusCtx
	}
	_ = socket.SetReadDeadline(frist)
	puffer := make([]byte, 4096)
	xmlPuffer := map[string]string{}
	for {
		n, quelle, err := socket.ReadFrom(puffer)
		if err != nil {
			return funde
		}
		ip, _, err := net.SplitHostPort(quelle.String())
		if err != nil {
			continue
		}
		s, beschreibung := leseSSDP(string(puffer[:n]))
		if alt, bekannt := funde[ip]; bekannt && alt.Gerätetyp != "" {
			continue
		}
		if s.Gerätetyp == "" && beschreibung == "" {
			continue
		}
		if beschreibung != "" {
			if xml, schon := xmlPuffer[beschreibung]; schon {
				s = mergeSSDP(s, xml)
			} else if xml := holeGerätebeschreibung(ctx, beschreibung, ip); xml != "" {
				xmlPuffer[beschreibung] = xml
				s = mergeSSDP(s, xml)
			} else {
				xmlPuffer[beschreibung] = ""
			}
		}
		funde[ip] = s
	}
}

// leseSSDP holt die zwei brauchbaren Kopfzeilen: Gerätetyp aus der USN und
// Beschreibungsdatei aus LOCATION.
func leseSSDP(antwort string) (spur, string) {
	var s spur
	var beschreibung string
	for _, zeile := range strings.Split(antwort, "\n") {
		kopf, wert, ok := strings.Cut(strings.TrimSpace(zeile), ":")
		if !ok {
			continue
		}
		switch strings.ToUpper(strings.TrimSpace(kopf)) {
		case "USN":
			// uuid:hersteller::urn:schemas-upnp-org:device:MediaRenderer:1
			if i := strings.Index(wert, "urn:"); i >= 0 {
				s.Gerätetyp = strings.TrimSpace(wert[i:])
			}
		case "LOCATION":
			if beschreibung == "" {
				beschreibung = strings.TrimSpace(wert)
			}
		}
	}
	return s, beschreibung
}

var (
	musterFreund     = regexp.MustCompile(`(?i)<friendlyName>([^<]{1,80})</friendlyName>`)
	musterHersteller = regexp.MustCompile(`(?i)<manufacturer>([^<]{1,60})</manufacturer>`)
	musterGerätetyp  = regexp.MustCompile(`(?i)<deviceType>([^<]{1,120})</deviceType>`)
)

// holeGerätebeschreibung lädt die XML-Datei, die ein SSDP-Gerät nennt – darin
// stehen Anzeigename und Hersteller klipp und klar. Die Adresse kommt von
// einem beliebigen Gerät im Netz; abgerufen wird sie darum nur als HTTP direkt
// bei dem Gerät, das geantwortet hat, und einem Weiterleitungsangebot folgt
// Homecloud nicht. Sonst könnte ein Gerät die Suchenden auf interne Dienste
// lotsen.
func holeGerätebeschreibung(ctx context.Context, ziel, geräteIP string) string {
	zielURL, err := url.Parse(ziel)
	if err != nil || !strings.EqualFold(zielURL.Scheme, "http") {
		return ""
	}
	rechner := zielURL.Hostname()
	if rechner == "" || !strings.EqualFold(rechner, geräteIP) {
		return ""
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, zielURL.String(), nil)
	if err != nil {
		return ""
	}
	antwort, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer antwort.Body.Close()
	if antwort.StatusCode != http.StatusOK {
		return ""
	}
	roh, err := io.ReadAll(io.LimitReader(antwort.Body, 64<<10))
	if err != nil {
		return ""
	}
	return string(roh)
}

func mergeSSDP(s spur, xml string) spur {
	if s.Freund == "" {
		if m := musterFreund.FindStringSubmatch(xml); m != nil {
			s.Freund = strings.TrimSpace(m[1])
		}
	}
	if s.Hersteller == "" {
		if m := musterHersteller.FindStringSubmatch(xml); m != nil {
			s.Hersteller = strings.TrimSpace(m[1])
		}
	}
	if s.Gerätetyp == "" {
		if m := musterGerätetyp.FindStringSubmatch(xml); m != nil {
			s.Gerätetyp = strings.TrimSpace(m[1])
		}
	}
	return s
}

// mdnsNamen fragt im Bonjour/Zeroconf-Raum zurück, wer hinter den Adressen
// steckt. Telefone und Player antworten dort eher als über gewöhnliches DNS,
// und ihr Name verrät dann die Geräteart.
func mdnsNamen(ctx context.Context, ipen []string) map[string]string {
	namen := map[string]string{}
	if len(ipen) == 0 {
		return namen
	}
	ctx, abbrechen := context.WithTimeout(ctx, 2*time.Second)
	defer abbrechen()
	belauschung := net.ListenConfig{Control: freigebig}
	socket, err := belauschung.ListenPacket(ctx, "udp4", ":5353")
	if err != nil {
		return namen // der Port gehört schon wem anderem – nichts zu machen
	}
	defer socket.Close()
	paketverbindung := ipv4.NewPacketConn(socket)
	gruppe := &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}
	schnittstellen, err := net.Interfaces()
	if err != nil {
		return namen
	}
	anwesend := false
	for i := range schnittstellen {
		if schnittstellen[i].Flags&net.FlagUp == 0 || schnittstellen[i].Flags&net.FlagMulticast == 0 || virtuellesGerät(schnittstellen[i].Name) {
			continue
		}
		if err := paketverbindung.JoinGroup(&schnittstellen[i], gruppe); err == nil {
			anwesend = true
		}
	}
	if !anwesend {
		return namen
	}
	fragen := map[string]string{} // Zeigername -> Adresse
	for _, ip := range ipen {
		frage, err := mdnsZeigerfrage(ip)
		if err != nil {
			continue
		}
		if _, err := socket.WriteTo(frage, gruppe); err == nil {
			fragen[zeigerName(ip)] = ip
		}
	}
	puffer := make([]byte, 9000)
	for {
		if err := socket.SetReadDeadline(deadlineVon(ctx)); err != nil {
			return namen
		}
		n, _, err := socket.ReadFrom(puffer)
		if err != nil {
			return namen
		}
		for zeiger, name := range leseMdns(puffer[:n]) {
			if ip, gesucht := fragen[zeiger]; gesucht {
				if _, schon := namen[ip]; !schon {
					namen[ip] = name
				}
			}
		}
	}
}

func deadlineVon(ctx context.Context) time.Time {
	if frist, ok := ctx.Deadline(); ok {
		return frist
	}
	return time.Now().Add(2 * time.Second)
}

// mdnsZeigerfrage baut die Rückwärtsfrage nach dem Namen einer Adresse.
func mdnsZeigerfrage(ip string) ([]byte, error) {
	zeiger, err := dnsmessage.NewName(umgekehrterZeiger(ip) + "in-addr.arpa.")
	if err != nil {
		return nil, err
	}
	nachricht := dnsmessage.Message{
		Questions: []dnsmessage.Question{{
			Name:  zeiger,
			Type:  dnsmessage.TypePTR,
			Class: dnsmessage.ClassINET,
		}},
	}
	return nachricht.Pack()
}

// umgekehrterZeiger macht aus "192.168.0.7" das Stück "7.0.168.192." einer
// Rückwärtsfrage (der Punkt hinten kommt vom Aufrufer dazu).
func umgekehrterZeiger(ip string) string {
	fe := strings.Split(ip, ".")
	for i, j := 0, len(fe)-1; i < j; i, j = i+1, j-1 {
		fe[i], fe[j] = fe[j], fe[i]
	}
	return strings.Join(fe, ".") + "."
}

// zeigerName ist der vollständige Rückwärtsname ("7.0.168.192.in-addr.arpa.")
// in Kleinbuchstaben – so, wie mDNS-Antworten ihn in den Köpfen tragen.
func zeigerName(ip string) string {
	return strings.ToLower(umgekehrterZeiger(ip) + "in-addr.arpa.")
}

// leseMdns extrahiert PTR-Namen und ordnet sie über die rückwärts befragte
// Frage (der Frageabschnitt wird mitgeliefert) der Adresse zu; Schlüssel ist
// der Zeigername in Kleinbuchstaben.
func leseMdns(paket []byte) map[string]string {
	namen := map[string]string{}
	var p dnsmessage.Parser
	if _, err := p.Start(paket); err != nil {
		return namen
	}
	// mDNS-Antworten lassen den Frageteil meist weg; gelesen wird der Name
	// aus den Antwortköpfen. Vor AllAnswers muss der Frageabschnitt geräumt
	// sein, falls er doch mitkommt.
	if err := p.SkipAllQuestions(); err != nil {
		return namen
	}
	antworten, err := p.AllAnswers()
	if err != nil {
		return namen
	}
	for _, a := range antworten {
		if a.Header.Type != dnsmessage.TypePTR {
			continue
		}
		zeiger := strings.ToLower(a.Header.Name.String())
		if !strings.HasSuffix(zeiger, "in-addr.arpa.") {
			continue
		}
		zeigerRessource, ok := a.Body.(*dnsmessage.PTRResource)
		if !ok {
			continue
		}
		name := strings.TrimSuffix(zeigerRessource.PTR.String(), ".")
		if name == "" || strings.HasPrefix(name, "_") {
			continue
		}
		if _, schon := namen[zeiger]; !schon {
			namen[zeiger] = name
		}
	}
	return namen
}
