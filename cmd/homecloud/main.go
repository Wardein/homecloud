// Homecloud ist ein Dashboard für den Raspberry Pi.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // Zeitzonen auch dann, wenn das System keine hat

	"golang.org/x/term"

	"homecloud/internal/assistant"
	"homecloud/internal/auth"
	"homecloud/internal/calendar"
	"homecloud/internal/config"
	"homecloud/internal/dashboard"
	"homecloud/internal/files"
	notestore "homecloud/internal/notes"
	"homecloud/internal/server"
	"homecloud/internal/store"
	calendarwidget "homecloud/internal/widgets/calendar"
	fileswidget "homecloud/internal/widgets/files"
	"homecloud/internal/widgets/links"
	"homecloud/internal/widgets/notes"
	"homecloud/internal/widgets/system"
	"homecloud/internal/widgets/weather"
	wolwidget "homecloud/internal/widgets/wol"
)

func main() {
	configPath := flag.String("config", "", "Pfad zur Konfigurationsdatei (TOML)")
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), `Aufruf:
  homecloud [-config DATEI]                Server starten
  homecloud [-config DATEI] useradd NAME   Benutzer anlegen
  homecloud [-config DATEI] files-path     Ordner des Dateien-Widgets ausgeben`)
		flag.PrintDefaults()
	}
	flag.Parse()

	if err := run(*configPath, flag.Args()); err != nil {
		slog.Error("Homecloud beendet", "err", err)
		os.Exit(1)
	}
}

func run(configPath string, args []string) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	if len(args) == 1 && args[0] == "files-path" { // für install.sh
		fmt.Println(cfg.Files.Path)
		return nil
	}
	if len(args) > 0 && (args[0] != "useradd" || len(args) != 2) {
		flag.Usage()
		return fmt.Errorf("unbekannter Aufruf: %q", args)
	}

	// Termine brauchen den Namen der Zeitzone; aus der Einstellung des Systems
	// lässt er sich nicht zuverlässig ablesen.
	zone, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		return fmt.Errorf("Zeitzone in der Konfiguration: %w", err)
	}
	time.Local = zone

	db, err := store.Open(cfg.Database)
	if err != nil {
		return err
	}
	defer db.Close()
	authService, err := auth.New(db)
	if err != nil {
		return err
	}

	if len(args) > 0 {
		return userAdd(authService, args[1])
	}

	dash := dashboard.New(db)
	linksWidget, err := links.New(db, dash)
	if err != nil {
		return err
	}
	dash.Register(linksWidget)
	postitWidget, err := notes.NewPostit(db, dash)
	if err != nil {
		return err
	}
	dash.Register(postitWidget)
	notesWidget, err := notes.New(db, dash)
	if err != nil {
		return err
	}
	dash.Register(notesWidget)
	systemWidget, err := system.New(cfg.Database)
	if err != nil {
		return err
	}
	dash.Register(systemWidget)
	go systemWidget.Run(context.Background())
	weatherWidget, err := weather.New(db, dash)
	if err != nil {
		return err
	}
	dash.Register(weatherWidget)
	wol, err := wolwidget.New(db, dash)
	if err != nil {
		return err
	}
	dash.Register(wol)
	events := calendar.NewStore(db)
	calendarWidget, err := calendarwidget.New(db, dash, authService, events)
	if err != nil {
		return err
	}
	dash.Register(calendarWidget)

	var filesHandler http.Handler
	if cfg.Files.Path != "" {
		fileStore, err := files.New(files.Options{
			Path: cfg.Files.Path, Writable: cfg.Files.Writable, RequireMount: cfg.Files.RequireMount,
			Protected: cfg.Files.Protected, MaxUpload: cfg.Files.MaxUploadGB * 1e9,
		})
		if err != nil {
			return err
		}
		filesWidget, err := fileswidget.New(fileStore)
		if err != nil {
			return err
		}
		dash.Register(filesWidget)
		filesHandler = filesWidget.Handler()
	}

	assistantHandler := assistant.NewHandler(assistant.Options{
		Events: events, Notes: notestore.NewStore(db), State: calendarWidget.State,
	})
	handler, err := server.New(authService, dash, calendar.NewHandler(events), assistantHandler, filesHandler, cfg.OIDC)
	if err != nil {
		return err
	}
	return serve(cfg, handler)
}

func userAdd(authService *auth.Service, name string) error {
	password, err := readPassword()
	if err != nil {
		return err
	}
	if err := authService.CreateUser(context.Background(), name, password); err != nil {
		return err
	}
	fmt.Printf("Benutzer %q angelegt.\n", name)
	return nil
}

// readPassword fragt im Terminal zweimal verdeckt nach. Ohne Terminal liest es
// eine Zeile von der Standardeingabe.
func readPassword() (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	var entries [2]string
	for i, prompt := range []string{"Passwort: ", "Passwort wiederholen: "} {
		fmt.Print(prompt)
		b, err := term.ReadPassword(fd)
		fmt.Println()
		if err != nil {
			return "", err
		}
		entries[i] = string(b)
	}
	if entries[0] != entries[1] {
		return "", errors.New("die Passwörter stimmen nicht überein")
	}
	return entries[0], nil
}

func serve(cfg config.Config, handler http.Handler) error {
	srv := &http.Server{
		Addr:    cfg.Listen,
		Handler: handler,
		// Kein Read-/WriteTimeout: große Up- und Downloads dürfen lange dauern.
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.ListenAndServe() }()
	slog.Info("Homecloud startet", "listen", cfg.Listen)

	select {
	case err := <-serveErr:
		return err
	case <-ctx.Done():
	}

	slog.Info("Homecloud fährt herunter")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return nil
}
