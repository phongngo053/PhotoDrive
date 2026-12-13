package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"

	"telecloud-capcut/internal/cache"
	"telecloud-capcut/internal/vfs"
	"telecloud-capcut/internal/writeback"
)

func defaultCacheDir() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "PhotoDriveCache")
	}
	return filepath.Join(dir, "PhotoDrive", "chunks")
}

type profile struct {
	ram, ssd, ahead int64
	workers         int
}

var profiles = map[string]profile{
	"Balanced":     {128, 50, 32, 4},
	"Photographer": {256, 100, 8, 3},
	"Video Editor": {512, 100, 64, 6},
	"Low Resource": {48, 10, 8, 1},
}

type mountMode struct {
	write, offline, resume, startup bool
}

func (m *mountMode) flags(f *flag.FlagSet) {
	f.BoolVar(&m.write, "writeback", true, "Write, sync and delete files online (-writeback=false for read-only)")
	f.BoolVar(&m.offline, "offline", false, "Read local snapshots without network")
	f.BoolVar(&m.resume, "resume", false, "Reopen the last remembered drive in desktop mode")
	f.BoolVar(&m.startup, "startup", false, "Resume in the notification area at Windows sign-in")
}

func (m *mountMode) resolve(explicit map[string]bool, pin string, remember bool) error {
	m.resume = m.resume || m.startup
	if m.offline {
		if (explicit["writeback"] && m.write) || pin != "" || remember {
			return fmt.Errorf("Offline mode is read-only")
		}
		m.write = false
	}
	if m.resume && (m.offline || pin != "") {
		return fmt.Errorf("Resume requires an online drive without -pin")
	}
	return nil
}

func main() {
	mountPoint := flag.String("mount", "P:", "Drive letter or mount point (e.g. P:)")
	baseURL := flag.String("url", os.Getenv("PHOTODRIVE_URL"), "TeleCloud server URL (or PHOTODRIVE_URL)")
	username := flag.String("user", os.Getenv("PHOTODRIVE_USER"), "TeleCloud username (or PHOTODRIVE_USER)")
	password := flag.String("pass", "", "TeleCloud password (or PHOTODRIVE_PASS)")
	cacheDir := flag.String("cache-dir", defaultCacheDir(), "SSD chunk cache directory")
	ramMB := flag.Int64("ram-mb", 128, "L1 RAM cache limit in MB")
	ssdGB := flag.Int64("ssd-gb", 50, "L2 SSD cache quota in GB")
	chunkMB := flag.Int64("chunk-mb", 4, "SSD cache chunk size in MB")
	readAheadMB := flag.Int64("readahead-mb", 32, "Sequential read-ahead window in MB")
	workers := flag.Int("workers", 4, "Background prefetch workers")
	mode := flag.String("profile", "", "Balanced, Photographer, Video Editor, Low Resource")
	var access mountMode
	access.flags(flag.CommandLine)
	desktop := flag.Bool("desktop", false, "Open mode picker and tray")
	dashboardEnabled := flag.Bool("dashboard", false, "Enable the optional web tools in the tray menu")
	remember := flag.Bool("remember", false, "Save password after login using Windows DPAPI")
	pin := flag.String("pin", "", "Download a read-only album snapshot before mounting")
	install := flag.Bool("install-sendto", false, "Install PhotoDrive Send To shortcut and exit")
	sending := flag.Bool("send", false, "Copy selected files or ZIP folders to mounted drive")
	flag.Parse()
	if *password == "" {
		*password = os.Getenv("PHOTODRIVE_PASS")
	}
	os.Unsetenv("PHOTODRIVE_PASS")
	if *install {
		if err := installShortcut(*mountPoint); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *sending {
		for _, src := range flag.Args() {
			if err := send(*mountPoint, src); err != nil {
				log.Fatal(err)
			}
		}
		return
	}
	explicit := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	if err := access.resolve(explicit, *pin, *remember); err != nil {
		log.Fatal(err)
	}
	if access.resume {
		*baseURL, *username, *password, *remember = "", "", "", false
	}
	if len(os.Args) == 1 || *dashboardEnabled || access.resume {
		*desktop = true
	}
	if *desktop && !access.offline && *pin == "" && showRunningDrive(*mountPoint, access.startup) {
		return
	}
	if err := checkDriveLetter(*mountPoint); err != nil {
		startupError(*desktop, err)
	}
	var setup func() error
	if *desktop && len(winfspMSI) > 0 {
		setup = func() error { return installWinFsp(*mountPoint) }
	}
	if err := ensureWinFsp(loadWinFsp, setup); err != nil {
		if err == context.Canceled {
			return
		}
		startupError(*desktop, err)
	}
	home, err := os.UserConfigDir()
	if err != nil {
		startupError(*desktop, err)
	}
	var prompt func(loginInput) (loginInput, error)
	if *desktop && !access.offline && (len(os.Args) == 1 || *username == "" || *password == "") {
		prompt = func(in loginInput) (loginInput, error) {
			in.Mount = *mountPoint
			if access.resume {
				return resumeLogin(in)
			}
			return promptLogin(in)
		}
	}
	provider, key, settings, err := connect(filepath.Join(home, "PhotoDrive"), loginInput{
		account: account{*baseURL, *username}, Password: *password, Remember: *remember,
	}, access.offline, prompt)
	if err == context.Canceled {
		return
	}
	if err != nil {
		startupError(*desktop, err)
	}
	// Another instance may have mounted while the login dialog was open.
	if err := checkDriveLetter(*mountPoint); err != nil {
		startupError(*desktop, err)
	}
	if *mode == "" {
		b, _ := os.ReadFile(filepath.Join(settings, "profile"))
		*mode = string(b)
		if *mode == "" {
			*mode = "Balanced"
		}
	}
	if _, ok := profiles[*mode]; !ok {
		startupError(*desktop, fmt.Errorf("Chế độ không hợp lệ (%s).", *mode))
	}
	configFor := func(name string) cache.Config {
		pr := profiles[name]
		if explicit["ram-mb"] {
			pr.ram = *ramMB
		}
		if explicit["ssd-gb"] {
			pr.ssd = *ssdGB
		}
		if explicit["readahead-mb"] {
			pr.ahead = *readAheadMB
		}
		if explicit["workers"] {
			pr.workers = *workers
		}
		cfg := cache.DefaultConfig(filepath.Join(*cacheDir, key, fmt.Sprint(*chunkMB)))
		cfg.RAMLimitBytes = pr.ram << 20
		cfg.SSDQuotaBytes = pr.ssd << 30
		cfg.ChunkSize = *chunkMB << 20
		cfg.ReadAheadBytes = pr.ahead << 20
		cfg.PrefetchWorkers = pr.workers
		return cfg
	}
	cCfg := configFor(*mode)
	if *chunkMB < 1 || *chunkMB > 64 || cCfg.PrefetchWorkers < 1 || cCfg.PrefetchWorkers > 32 || cCfg.RAMLimitBytes < 1 || cCfg.SSDQuotaBytes < 1 || cCfg.ReadAheadBytes < 0 {
		startupError(*desktop, fmt.Errorf("Cấu hình bộ nhớ đệm không hợp lệ."))
	}
	root, err := os.UserCacheDir()
	if err != nil {
		startupError(*desktop, err)
	}
	pending := make(chan pendingUpdate, 1)
	defer func() {
		select {
		case p := <-pending:
			p.replace(*mountPoint, access.write)
		default:
		}
	}()
	journal, err := writeback.Open(filepath.Join(root, "PhotoDrive", "library", key), provider)
	if err != nil {
		startupError(*desktop, err)
	}
	defer journal.Close()
	sc, err := cache.NewSmartCache(cCfg, provider)
	if err != nil {
		startupError(*desktop, fmt.Errorf("Không khởi tạo được bộ nhớ đệm. %w", err))
	}
	defer sc.Close()
	journal.Schedule = sc.Schedule

	ctx, stop := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	defer func() { stop(); wg.Wait() }()
	if *pin != "" {
		if err = journal.Pin(ctx, *pin); err != nil {
			startupError(*desktop, err)
		}
	}
	pfs := vfs.NewLocalFS(journal, sc, access.write)
	host, opts := pfs.MountConfig()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		log.Println("Unmounting PhotoDrive...")
		host.Unmount()
	}()

	if access.write {
		wg.Go(func() { journal.Run(ctx) })
	}
	if *desktop {
		ui := trayOptions{Owner: os.Getpid(), Icon: appIcon, Layout: modeLayout, Mode: *mode, Mount: *mountPoint, Offline: access.offline, Writable: access.write}
		ui.Background = access.startup
		if *dashboardEnabled {
			ui.Tools, err = startDashboard(ctx, &wg, journal, sc, *mountPoint, access.write, access.offline)
			if err != nil {
				startupError(*desktop, err)
			}
		}
		apply := func(name string) error {
			if err := saveProfile(settings, name); err != nil {
				return err
			}
			sc.Tune(configFor(name))
			return nil
		}
		var updates chan struct{}
		if len(winfspMSI) != 0 && !access.offline && driveLetter(*mountPoint) {
			updates = make(chan struct{})
			wg.Go(func() { watchUpdates(ctx, updates, pending, host.Unmount) })
		}
		if err = startTray(ctx, &wg, ui, journal, apply, func() { host.Unmount() }, updates); err != nil {
			startupError(*desktop, err)
		}
	}
	fmt.Printf("Mounting PhotoDrive at %s (writeback=%t) ...\n", *mountPoint, access.write)
	if !host.Mount(*mountPoint, opts) {
		startupError(*desktop, fmt.Errorf("Không tạo được ổ %s Hãy kiểm tra WinFsp và đảm bảo ổ đĩa chưa được sử dụng.", *mountPoint))
	}

	if *desktop {
		return
	}
	st := sc.Stats()
	log.Printf("Unmounted cleanly. Cache stats: L1Hits=%d L2Hits=%d L3Fetches=%d SSDBytes=%.2fMB",
		st.L1Hits, st.L2Hits, st.L3Fetches, float64(st.SSDBytes)/(1024*1024))
}
