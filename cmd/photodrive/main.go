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
	write := flag.Bool("writeback", false, "Enable local writes and publish queued files")
	offline := flag.Bool("offline", false, "Read local snapshots without network")
	desktop := flag.Bool("desktop", false, "Open mode picker and tray")
	resume := flag.Bool("resume", false, "Reopen the last remembered drive read-only in desktop mode")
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
	if *offline && (*write || *pin != "" || *remember) {
		log.Fatal("Offline mode is read-only")
	}

	if *resume {
		if *offline || *write || *pin != "" {
			log.Fatal("Resume requires a read-only online drive")
		}
		*baseURL, *username, *password, *remember = "", "", "", false
	}
	if len(os.Args) == 1 || *dashboardEnabled || *resume {
		*desktop = true
	}
	home, err := os.UserConfigDir()
	if err != nil {
		log.Fatal(err)
	}
	var prompt func(loginInput) (loginInput, error)
	if *desktop && !*offline && (len(os.Args) == 1 || *username == "" || *password == "") {
		prompt = promptLogin
		if *resume {
			prompt = resumeLogin
		}
	}
	provider, key, settings, err := connect(filepath.Join(home, "PhotoDrive"), loginInput{
		account: account{*baseURL, *username}, Password: *password, Remember: *remember,
	}, *offline, prompt)
	if err == context.Canceled {
		return
	}
	if err != nil {
		log.Fatal(err)
	}
	if *mode == "" {
		b, _ := os.ReadFile(filepath.Join(settings, "profile"))
		*mode = string(b)
		if *mode == "" {
			*mode = "Balanced"
		}
	}
	if _, ok := profiles[*mode]; !ok {
		log.Fatal("Unknown profile")
	}
	explicit := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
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
		log.Fatal("Invalid cache settings")
	}
	root, err := os.UserCacheDir()
	if err != nil {
		log.Fatal(err)
	}
	journal, err := writeback.Open(filepath.Join(root, "PhotoDrive", "library", key), provider)
	if err != nil {
		log.Fatal(err)
	}
	defer journal.Close()
	sc, err := cache.NewSmartCache(cCfg, provider)
	if err != nil {
		log.Fatalf("SmartCache init failed: %v", err)
	}
	defer sc.Close()
	journal.Schedule = sc.Schedule

	ctx, stop := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	defer func() { stop(); wg.Wait() }()
	if *pin != "" {
		if err = journal.Pin(ctx, *pin); err != nil {
			log.Fatal(err)
		}
	}
	pfs := vfs.NewLocalFS(journal, sc, *write)
	host, opts := pfs.MountConfig()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		log.Println("Unmounting PhotoDrive...")
		host.Unmount()
	}()

	if *write {
		wg.Go(func() { journal.Run(ctx) })
	}
	if *desktop {
		ui := trayOptions{Owner: os.Getpid(), Icon: appIcon, Layout: modeLayout, Mode: *mode, Mount: *mountPoint, Offline: *offline, Writable: *write}
		if *dashboardEnabled {
			ui.Tools, err = startDashboard(ctx, &wg, journal, sc, *mountPoint, *write, *offline)
			if err != nil {
				log.Fatal(err)
			}
		}
		apply := func(name string) error {
			if err := saveProfile(settings, name); err != nil {
				return err
			}
			sc.Tune(configFor(name))
			return nil
		}
		if err = startTray(ctx, &wg, ui, apply, func() { host.Unmount() }); err != nil {
			log.Fatal(err)
		}
	}
	fmt.Printf("Mounting PhotoDrive at %s (writeback=%t) ...\n", *mountPoint, *write)
	if !host.Mount(*mountPoint, opts) {
		log.Fatalf("Failed to mount %s (ensure WinFsp is installed and drive letter %s is free)", *mountPoint, *mountPoint)
	}

	if *desktop {
		return
	}
	st := sc.Stats()
	log.Printf("Unmounted cleanly. Cache stats: L1Hits=%d L2Hits=%d L3Fetches=%d SSDBytes=%.2fMB",
		st.L1Hits, st.L2Hits, st.L3Fetches, float64(st.SSDBytes)/(1024*1024))
}
