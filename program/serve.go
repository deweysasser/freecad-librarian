package program

import (
	"context"
	"errors"
	"fmt"
	stdlog "log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/rs/zerolog/log"
	"golang.org/x/sys/unix"

	"github.com/deweysasser/freecad-librarian/internal/auth"
	"github.com/deweysasser/freecad-librarian/internal/bambuddy"
	"github.com/deweysasser/freecad-librarian/internal/convert"
	"github.com/deweysasser/freecad-librarian/internal/library"
	"github.com/deweysasser/freecad-librarian/internal/store"
	"github.com/deweysasser/freecad-librarian/internal/web"
	"github.com/deweysasser/freecad-librarian/internal/work"
)

// Serve runs the server.
type Serve struct {
	Listen        NotBlank `env:"FCL_LISTEN" default:"127.0.0.1:8080" help:"Address to serve on. Put a reverse proxy with https in front"`
	Data          Dir      `env:"FCL_DATA" required:"" help:"Folder for the database, the cache and files that uploads have replaced. Back up the database and 'replaced'"`
	Library       Dir      `env:"FCL_LIBRARY" required:"" help:"Folder with everyone's folders"`
	Converter     string   `env:"FCL_CONVERTER" default:"/run/freecad-convert/convert.sock" help:"Unix socket that starts a converter for each connection, or 'exec:' and a command that runs one, split at spaces. A podman run needs --log-driver=none -a stdin -a stdout, or every result is copied to the journal"`
	MetricsListen string   `env:"FCL_METRICS_LISTEN" help:"Address for /metrics, for Prometheus. It asks nobody to sign in. Without this there are no metrics"`

	BambuddyURL string `name:"bambuddy-url" env:"FCL_BAMBUDDY_URL" help:"Address of the Bambuddy that people can send 3MF files to. It also needs LIBRARIAN_KEY in the environment, 32 bytes in base64, to protect their Bambuddy keys in the database"`

	AuthSettings
}

// leaving is how long requests have to end when the server stops.
const leaving = 3 * time.Second

// Run serves until ctx ends or a signal asks it to stop.
func (s *Serve) Run(ctx context.Context) error {
	dial, err := dialer(given(s.Converter))
	if err != nil {
		return err
	}
	listen := string(s.Listen)
	settings, err := s.Config(listen, string(s.Library))
	if err != nil {
		return err
	}
	to, err := s.export()
	if err != nil {
		return err
	}
	unlock, err := lock(filepath.Join(string(s.Data), "lock"))
	if err != nil {
		return err
	}
	defer unlock()
	st, err := store.Open(filepath.Join(string(s.Data), databaseName))
	if err != nil {
		return err
	}
	defer st.Close()

	ctx, cancel := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	signedIn, err := auth.New(ctx, settings, st, log.Logger)
	if err != nil {
		return err
	}
	lib := library.New(string(s.Library), st, log.Logger)
	lib.ReplacedDir = filepath.Join(string(s.Data), "replaced")
	queue := work.New(&convert.Client{Dial: dial}, lib, st, filepath.Join(string(s.Data), "cache"))
	server, err := web.New(ctx, signedIn, st, lib, queue, to, log.Logger)
	if err != nil {
		return err
	}

	// All addresses are taken before anything starts.
	sites := map[string]http.Handler{listen: server.Handler()}
	if at := given(s.MetricsListen); at != "" {
		if at == listen {
			return errors.New("--metrics-listen must be another address than --listen, as it asks nobody to sign in")
		}
		sites[at] = server.Metrics()
	}
	listeners := map[string]net.Listener{}
	for at := range sites {
		l, err := net.Listen("tcp", at)
		if err != nil {
			return err
		}
		defer l.Close()
		listeners[at] = l
	}

	var running sync.WaitGroup
	failed := make(chan error, 2+len(sites))
	start := func(run func() error) {
		running.Go(func() {
			if err := run(); err != nil {
				failed <- err
				cancel()
			}
		})
	}
	start(func() error { return lib.Run(ctx) })
	start(func() error { return queue.Run(ctx) })
	var busy sync.RWMutex // read-locked by each request
	var servers []*http.Server
	for at, site := range sites {
		h := &http.Server{
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				busy.RLock()
				defer busy.RUnlock()
				site.ServeHTTP(w, r)
			}),
			// The rest of a request, and the answer, may take long. The handler limits each part of them.
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       2 * time.Minute,
			MaxHeaderBytes:    32 << 10,
			ErrorLog:          stdlog.New(log.Logger, "", 0),
		}
		servers = append(servers, h)
		start(func() error {
			if err := h.Serve(listeners[at]); !errors.Is(err, http.ErrServerClosed) {
				return err
			}
			return nil
		})
	}
	log.Info().Str("listen", listen).Str("version", Version).Msg("Serving")

	<-ctx.Done()
	cancel() // another signal ends the program at once
	log.Info().Msg("Stopping")
	for _, h := range servers {
		running.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), leaving)
			defer cancel()
			if h.Shutdown(ctx) != nil {
				_ = h.Close() // what still runs finds its connection gone
			}
		})
	}
	running.Wait()
	busy.Lock() // an upload that broke off has removed its part by then
	server.Wait()
	select {
	case err := <-failed:
		return err
	default:
		return nil
	}
}

// export reads the settings for 3MF files and Bambuddy. LIBRARIAN_KEY is no flag, so that no help or
// error can show it.
func (s *Serve) export() (web.Export, error) {
	to := web.Export{Dir: filepath.Join(string(s.Data), "exports")}
	var err error
	if at := given(s.BambuddyURL); at != "" {
		if to.Bambuddy, err = bambuddy.Parse(at); err != nil {
			return to, fmt.Errorf("--bambuddy-url: %w", err)
		}
		if !to.Bambuddy.Private() {
			log.Warn().Msg("--bambuddy-url begins with http, so people's Bambuddy keys go over the network as plain text")
		}
	}
	if key := given(os.Getenv("LIBRARIAN_KEY")); key != "" {
		if to.Keys, err = store.NewSealer(key); err != nil {
			return to, fmt.Errorf("LIBRARIAN_KEY: %w", err)
		}
	} else if to.Bambuddy != nil {
		log.Warn().Msg("Nobody can send to Bambuddy, as LIBRARIAN_KEY is not set")
	}
	return to, nil
}

// dialer reads --converter.
func dialer(converter string) (convert.Dialer, error) {
	command, ok := strings.CutPrefix(converter, "exec:")
	if !ok {
		return convert.Socket(strings.TrimPrefix(converter, "unix:")), nil
	}
	argv := strings.Fields(command)
	if len(argv) == 0 {
		return nil, errors.New("--converter: there is no command after exec:")
	}
	return convert.Command(argv...), nil
}

// lock keeps a second server away from the same data. The system unlocks when the program ends,
// however that happens.
func lock(name string) (unlock func(), err error) {
	f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, errors.New("--data: another server is using this folder")
		}
		return nil, fmt.Errorf("--data: %w", err)
	}
	return func() { _ = f.Close() }, nil
}
