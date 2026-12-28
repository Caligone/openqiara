// Command openqiara-installer prepares a Qiara camera's SD card for
// OpenQiara from a page in the browser, on macOS, Windows and Linux (#95).
//
// It is an app with its own window: the guide is a page served on
// 127.0.0.1 and shown in the system's web view (WebKit, WebView2,
// webkit2gtk), no browser. The card is saved before anything is written,
// then patched with the latest openqiarad release.
//
// -image points at an image of a card, which stands for a card reader's.
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/caligone/openqiara/internal/ota"
	"github.com/caligone/openqiara/internal/sdcard"
)

//go:embed index.html images
var assets embed.FS

const repo = "Caligone/openqiara"

// card is an SD card the page can pick.
type card struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size"`
	path string // raw device, or image
}

// status is the running or last task, polled by the page.
type status struct {
	Task    string `json:"task"` // backup, install
	Step    string `json:"step"` // backup, download, prepare, done
	Done    int64  `json:"done"`
	Total   int64  `json:"total"`
	Running bool   `json:"running"`
	Error   string `json:"error,omitempty"`
	// Blocked: Windows refused the writes, its controlled folder access
	// (ransomware protection) not knowing the installer. The page explains
	// how to allow it.
	Blocked bool `json:"blocked,omitempty"`
}

type server struct {
	token   string
	image   *card  // -image: an image standing for a card
	virtual bool   // list disk images among the cards
	folder  string // where the backup and the generated SSH key go

	mu       sync.Mutex
	st       status
	cards    []card              // as last listed
	open     map[string]*os.File // card id → its device, open for reading and writing
	backedUp map[string]string   // card id → backup path
	ejected  bool                // the card was ejected after the install
	keyPath  string              // generated private key, once installed
}

func main() {
	image := flag.String("image", demoImage, "image of a camera's SD card, standing for the card")
	serve := flag.Bool("serve", false, "only serve the page and print its address, no window")
	folder := flag.String("folder", "", "where the backup and the SSH key go (default ~/Copie carte Qiara)")
	start := flag.Int("screen", 0, "screen to open on, to try one (6: the end, finding the camera)")
	virtual := flag.Bool("virtual", demoVirtual != "", "list disk images among the cards, to try on an attached image")
	flag.Parse()
	if !singleInstance() {
		return
	}

	if *folder == "" {
		*folder = demoFolder
	}
	if *folder == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			log.Fatal(err)
		}
		// Not ~/OpenQiara: a clone of the repo may already be there.
		*folder = filepath.Join(home, "Copie carte Qiara")
	}
	// A log next to the copy: the window has no console, and a user can
	// send it when an install fails.
	if err := os.MkdirAll(*folder, 0o755); err == nil {
		if f, err := os.OpenFile(filepath.Join(*folder, "installateur.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
			// The file first: under Windows the GUI app has no stderr, and
			// MultiWriter stops at the first writer that fails.
			log.SetOutput(io.MultiWriter(f, os.Stderr))
		}
	}
	log.Printf("installer started on %s", runtime.GOOS)
	s := &server{token: randomHex(16), folder: *folder, virtual: *virtual,
		open: map[string]*os.File{}, backedUp: map[string]string{}}
	if *image != "" {
		st, err := os.Stat(*image)
		if err != nil {
			log.Fatal(err)
		}
		s.image = &card{ID: "image", Name: filepath.Base(*image), Size: st.Size(), path: *image}
		f, err := os.OpenFile(*image, os.O_RDWR, 0)
		if err != nil {
			log.Fatal(err)
		}
		s.open["image"] = f
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	url := fmt.Sprintf("http://%s/?t=%s#%d", ln.Addr(), s.token, *start)
	if *serve {
		fmt.Println("OpenQiara installer:", url)
		log.Fatal(http.Serve(ln, s.routes()))
	}
	go func() { log.Fatal(http.Serve(ln, s.routes())) }()

	runWindow(url)
}

// Defaults set at build time (-ldflags -X) for a test build that runs from
// a double-click, where no flag can be passed.
var demoImage, demoFolder, demoVirtual string

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(assets))
	mux.HandleFunc("GET /api/state", s.handleState)
	mux.HandleFunc("POST /api/cards", s.handleCards)
	mux.HandleFunc("POST /api/access", s.handleAccess)
	mux.HandleFunc("POST /api/backup", s.handleBackup)
	mux.HandleFunc("POST /api/install", s.handleInstall)
	mux.HandleFunc("POST /api/find", s.handleFind)
	return s.guard(mux)
}

// handleFind looks once for the camera on the network (findCameras); the
// page asks again while the camera starts.
func (s *server) handleFind(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string][]string{"cameras": findCameras(r.Context())})
}

// guard keeps other sites the browser has open off the API: they cannot
// send the token header without the page's origin.
func (s *server) guard(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") && r.Header.Get("X-Token") != s.token {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func (s *server) handleState(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	writeJSON(w, map[string]any{
		"folder":    folderLabel(s.folder),
		"os":        runtime.GOOS,
		"status":    s.st,
		"backed_up": s.backedUp,
		"key_path":  s.keyPath,
		"ejected":   s.ejected,
	})
}

// handleCards lists the cards again, when the page shows them.
func (s *server) handleCards(w http.ResponseWriter, _ *http.Request) {
	cards, err := systemCards(s.virtual)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if s.image != nil {
		cards = append([]card{*s.image}, cards...)
	}
	if cards == nil {
		cards = []card{} // [], not null: the page goes through it
	}
	s.mu.Lock()
	s.cards = cards
	s.mu.Unlock()
	writeJSON(w, cards)
}

// handleAccess opens the card to the app, then checks it comes from a
// Qiara camera.
func (s *server) handleAccess(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Card string `json:"card"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	c, ok := s.card(body.Card)
	if !ok {
		http.Error(w, "carte inconnue", http.StatusBadRequest)
		return
	}
	// Opened once, the password asked once: the backup and the install use
	// it, until the installer quits.
	f := s.device(c.ID)
	if f == nil {
		var err error
		if f, err = openCard(c); err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		s.mu.Lock()
		s.open[c.ID] = f
		s.mu.Unlock()
	}
	if err := sdcard.Check(f); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// device is the card's open device, nil before access was granted.
func (s *server) device(id string) *os.File {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.open[id]
}

func (s *server) card(id string) (card, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.cards {
		if c.ID == id {
			return c, true
		}
	}
	return card{}, false
}

// start runs task in the background, one at a time.
func (s *server) start(w http.ResponseWriter, task string, run func() error) {
	s.mu.Lock()
	if s.st.Running {
		s.mu.Unlock()
		http.Error(w, "une tâche est déjà en cours", http.StatusConflict)
		return
	}
	s.st = status{Task: task, Running: true}
	s.mu.Unlock()
	go func() {
		err := run()
		s.mu.Lock()
		defer s.mu.Unlock()
		s.st.Running = false
		if err != nil {
			log.Printf("%s: %v", task, err)
			s.st.Error = err.Error()
			s.st.Blocked = runtime.GOOS == "windows" && errors.Is(err, fs.ErrPermission)
			return
		}
		log.Printf("%s: done", task)
		s.st.Step = "done"
	}()
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *server) progress(step string, done, total int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.Step, s.st.Done, s.st.Total = step, done, total
}

func (s *server) handleBackup(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Card string `json:"card"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	c, ok := s.card(body.Card)
	if !ok {
		http.Error(w, "carte inconnue", http.StatusBadRequest)
		return
	}
	dst := filepath.Join(s.folder, "sauvegarde-"+time.Now().Format("2006-01-02-1504")+".img")
	s.start(w, "backup", func() error {
		if err := os.MkdirAll(s.folder, 0o700); err != nil {
			return err
		}
		f := s.device(c.ID)
		if f == nil {
			return errors.New("carte pas encore choisie")
		}
		s.progress("backup", 0, c.Size)
		if err := sdcard.Backup(context.Background(), dst, f, c.Size, func(done, total int64) { s.progress("backup", done, total) }); err != nil {
			return err
		}
		s.mu.Lock()
		s.backedUp[c.ID] = dst
		s.mu.Unlock()
		return nil
	})
}

func (s *server) handleInstall(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Card     string `json:"card"`
		WifiSSID string `json:"wifi_ssid"`
		WifiPass string `json:"wifi_pass"`
		SSHKey   string `json:"ssh_key"` // empty: generate one
		// The user chose to go on without a copy, a card already copied
		// say: installing again on it to change the Wi-Fi.
		NoBackup bool `json:"no_backup"`
		// One more camera, paired to the one installed first (#96).
		Satellite bool `json:"satellite"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "requête invalide", http.StatusBadRequest)
		return
	}
	c, ok := s.card(body.Card)
	if !ok {
		http.Error(w, "carte inconnue", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	_, saved := s.backedUp[c.ID]
	s.mu.Unlock()
	if !saved && !body.NoBackup {
		http.Error(w, "copier la carte d'abord", http.StatusConflict)
		return
	}
	s.start(w, "install", func() error {
		s.progress("download", 0, 0)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		tag, err := latestTag(ctx)
		if err != nil {
			return fmt.Errorf("dernière version introuvable : %w", err)
		}
		daemon, err := fetchVerified(ctx, tag, ota.AssetName)
		if err != nil {
			return err
		}
		bootSh, err := fetchVerified(ctx, tag, "camera_boot.sh")
		if err != nil {
			return err
		}
		pub := []byte(strings.TrimSpace(body.SSHKey) + "\n")
		keyPath := ""
		if strings.TrimSpace(body.SSHKey) == "" {
			if pub, keyPath, err = s.generateKey(); err != nil {
				return fmt.Errorf("clé SSH : %w", err)
			}
		}
		s.progress("prepare", 0, 0)
		f := s.device(c.ID)
		if f == nil {
			return errors.New("carte pas encore choisie")
		}
		err = sdcard.Prepare(f, sdcard.Install{
			Daemon: daemon, BootSh: bootSh,
			WifiSSID: body.WifiSSID, WifiPass: body.WifiPass, SSHPubKey: pub,
			Satellite: body.Satellite,
		})
		if err != nil {
			return err
		}
		// Done with the card: eject it, so that it can be pulled out.
		s.mu.Lock()
		s.keyPath = keyPath
		delete(s.open, c.ID)
		s.mu.Unlock()
		_ = f.Close()
		ejected := c.ID != "image" && ejectCard(c) == nil
		s.mu.Lock()
		s.ejected = ejected
		s.mu.Unlock()
		return nil
	})
}

// folderLabel names the folder as a Finder or Explorer user sees it: by
// its name, in their personal folder, rather than by its path.
func folderLabel(dir string) string {
	if home, err := os.UserHomeDir(); err == nil && filepath.Dir(dir) == home {
		return "« " + filepath.Base(dir) + " », dans votre dossier personnel"
	}
	return dir
}

// generateKey creates an SSH key pair in the folder, the private key kept
// for a rescue, and returns the public key.
func (s *server) generateKey() (pub []byte, path string, err error) {
	pk, sk, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, "", err
	}
	block, err := ssh.MarshalPrivateKey(sk, "openqiara")
	if err != nil {
		return nil, "", err
	}
	sshPub, err := ssh.NewPublicKey(pk)
	if err != nil {
		return nil, "", err
	}
	if err := os.MkdirAll(s.folder, 0o700); err != nil {
		return nil, "", err
	}
	path = filepath.Join(s.folder, "openqiara_ed25519")
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		return nil, "", err
	}
	pub = ssh.MarshalAuthorizedKey(sshPub)
	return pub, path, os.WriteFile(path+".pub", pub, 0o644)
}

// latestTag is the latest release, prereleases included.
func latestTag(ctx context.Context) (string, error) {
	res, err := ota.NewClient("installer", nil).CheckLatest(ctx, true)
	if err != nil {
		return "", err
	}
	if res.Latest.TagName == "" {
		return "", errors.New("aucune release publiée")
	}
	return res.Latest.TagName, nil
}

// fetchVerified downloads a release asset and checks it against the
// release's SHA256SUMS.
func fetchVerified(ctx context.Context, tag, name string) ([]byte, error) {
	base := fmt.Sprintf("https://github.com/%s/releases/download/%s/", repo, tag)
	data, err := fetch(ctx, base+name)
	if err != nil {
		return nil, fmt.Errorf("téléchargement de %s : %w", name, err)
	}
	sums, err := fetch(ctx, base+ota.ChecksumsName)
	if err != nil {
		return nil, fmt.Errorf("téléchargement des empreintes : %w", err)
	}
	sum := sha256.Sum256(data)
	for _, line := range strings.Split(string(sums), "\n") {
		// Listed with their path in the repo (scripts/camera_boot.sh).
		if f := strings.Fields(line); len(f) == 2 && path.Base(strings.TrimPrefix(f[1], "*")) == name {
			if !strings.EqualFold(f[0], hex.EncodeToString(sum[:])) {
				return nil, fmt.Errorf("%s : empreinte différente, téléchargement corrompu", name)
			}
			return data, nil
		}
	}
	return nil, fmt.Errorf("%s : pas d'empreinte dans la release", name)
}

func fetch(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}
