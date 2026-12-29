package app

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/Leonisaurov/punto-de-venta/internal/httpapi"
	"github.com/Leonisaurov/punto-de-venta/internal/keycustody"
	"github.com/Leonisaurov/punto-de-venta/internal/server"
)

const (
	syntheticDirectoryPrefix = "punto-de-venta-synthetic-"
	syntheticMarkerFilename  = ".pvd-synthetic-fixture"
)

var (
	ErrInvalidMode                         = errors.New("el modo de aplicación no es válido")
	ErrModeUnavailable                     = errors.New("el modo de aplicación no está disponible")
	ErrInvalidConfig                       = errors.New("la configuración de aplicación no es válida")
	ErrInvalidPath                         = errors.New("la ruta de aplicación no es válida")
	ErrPathOverlap                         = errors.New("las rutas sintética y persistente se traslapan")
	ErrDemoDataDirectory                   = errors.New("el modo demo no puede usar un directorio de datos persistente")
	ErrSyntheticDataDirectory              = errors.New("el modo sintético siempre crea su propio directorio temporal")
	ErrUnsafeSyntheticPath                 = errors.New("la instalación sintética no es un fixture temporal aislado")
	ErrVaultAlreadyAttached                = errors.New("ya hay un Vault sintético vinculado")
	ErrInitializationConfirmationRequired  = errors.New("se requiere confirmación local para inicializar el modo sintético")
	ErrOwnerEnrollmentConfirmationRequired = errors.New("se requiere confirmación local para vincular al primer propietario sintético")
	ErrSyntheticSecretsMustDiffer          = errors.New("la frase de desbloqueo y la contraseña de actor deben ser distintas")
	ErrApplicationClosed                   = errors.New("la aplicación está cerrada")
	ErrApplicationRunning                  = errors.New("el servidor de aplicación ya está activo")
)

type Mode string

const (
	ModeDemo       Mode = "demo"
	ModeSynthetic  Mode = "synthetic"
	ModeProduction Mode = "production"
	ModeRealData   Mode = "real-data"
	ModePersistent Mode = "persistent"
)

type Config struct {
	Mode           Mode
	ListenAddress  string
	Version        string
	ExecutablePath string
	DataDirectory  string
}

type Paths struct {
	DataDirectory string
}

type Application struct {
	mu                 sync.Mutex
	closeMu            sync.Mutex
	config             Config
	paths              Paths
	handler            http.Handler
	vault              *keycustody.Vault
	syntheticRoot      string
	syntheticInfo      SyntheticInfo
	initializing       bool
	initializationDone chan struct{}
	closed             bool
	running            bool
	runCancel          context.CancelFunc
	runDone            chan struct{}
	closeErr           error
}

// Compose validates configuration and builds the demo HTTP application without
// opening, creating, or unlocking persistent storage.
func Compose(config Config) (*Application, error) {
	paths, err := validateConfig(config)
	if err != nil {
		return nil, err
	}
	var handler http.Handler
	if config.Mode == ModeDemo {
		handler = httpapi.NewHandler(config.Version)
	}
	return &Application{
		config:  config,
		paths:   paths,
		handler: handler,
	}, nil
}

// Validate checks the supported mode, loopback-only demo address, version,
// and portable data-path configuration.
func (config Config) Validate() error {
	_, err := validateConfig(config)
	return err
}

func validateConfig(config Config) (Paths, error) {
	switch config.Mode {
	case ModeProduction, ModeRealData, ModePersistent:
		return Paths{}, ErrModeUnavailable
	case ModeDemo, ModeSynthetic:
	default:
		return Paths{}, ErrInvalidMode
	}
	if config.DataDirectory != "" {
		if config.Mode == ModeSynthetic {
			return Paths{}, ErrSyntheticDataDirectory
		}
		return Paths{}, ErrDemoDataDirectory
	}
	if strings.TrimSpace(config.Version) == "" || strings.ContainsRune(config.Version, '\x00') || !isLoopbackAddress(config.ListenAddress) {
		return Paths{}, ErrInvalidConfig
	}
	if config.Mode == ModeSynthetic && !isSyntheticAddress(config.ListenAddress) {
		return Paths{}, ErrInvalidConfig
	}
	return ResolvePaths(config.ExecutablePath, config.DataDirectory)
}

// ResolvePaths computes the persistent data directory without creating or
// modifying filesystem entries. An empty override selects the portable
// directory beside the executable; a custom directory must be absolute.
func ResolvePaths(executablePath, dataDirectory string) (Paths, error) {
	executable, err := validateAbsolutePath(executablePath)
	if err != nil {
		return Paths{}, ErrInvalidPath
	}
	if info, err := os.Lstat(executable); err == nil && !info.Mode().IsRegular() {
		return Paths{}, ErrInvalidPath
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Paths{}, ErrInvalidPath
	}

	dataPath := dataDirectory
	if dataPath == "" {
		dataPath = filepath.Join(filepath.Dir(executable), "data")
	}
	dataPath, err = validateAbsolutePath(dataPath)
	if err != nil {
		return Paths{}, ErrInvalidPath
	}
	if info, err := os.Lstat(dataPath); err == nil && !info.IsDir() {
		return Paths{}, ErrInvalidPath
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Paths{}, ErrInvalidPath
	}
	return Paths{DataDirectory: dataPath}, nil
}

// ValidateSyntheticSeparation rejects equal or nested synthetic and
// persistent paths, including case-only aliases on Windows.
func ValidateSyntheticSeparation(persistentPath, syntheticPath string) error {
	persistent, err := validateAbsolutePath(persistentPath)
	if err != nil {
		return ErrInvalidPath
	}
	synthetic, err := validateAbsolutePath(syntheticPath)
	if err != nil {
		return ErrInvalidPath
	}
	if pathContains(persistent, synthetic) || pathContains(synthetic, persistent) {
		return ErrPathOverlap
	}
	return nil
}

// Run serves the embedded demo interface until its context is cancelled.
func (application *Application) Run(ctx context.Context) error {
	if application == nil || ctx == nil {
		return ErrInvalidConfig
	}
	if application.config.Mode == ModeSynthetic {
		return application.RunWithReady(ctx, nil)
	}
	application.mu.Lock()
	if application.closed {
		application.mu.Unlock()
		return ErrApplicationClosed
	}
	if application.running {
		application.mu.Unlock()
		return ErrApplicationRunning
	}
	runContext, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	application.running = true
	application.runCancel = cancel
	application.runDone = done
	address := application.config.ListenAddress
	handler := application.handler
	application.mu.Unlock()

	err := server.Run(runContext, address, handler)
	cancel()
	application.mu.Lock()
	application.running = false
	application.runCancel = nil
	application.runDone = nil
	close(done)
	application.mu.Unlock()
	return err
}

// openSyntheticVault explicitly attaches a locked Vault for a generated,
// marked fixture below the operating-system temporary directory. Demo startup
// never calls this method and cannot attach an arbitrary installation.
func (application *Application) openSyntheticVault(directory string) error {
	if application == nil {
		return ErrInvalidConfig
	}
	application.mu.Lock()
	defer application.mu.Unlock()
	if application.closed {
		return ErrApplicationClosed
	}
	if application.config.Mode != ModeDemo {
		return ErrModeUnavailable
	}
	if application.vault != nil {
		return ErrVaultAlreadyAttached
	}
	path, err := validateAbsolutePath(directory)
	if err != nil || !isGeneratedSyntheticInstallation(path) {
		return ErrUnsafeSyntheticPath
	}
	if err := ValidateSyntheticSeparation(application.paths.DataDirectory, path); err != nil {
		return ErrUnsafeSyntheticPath
	}
	vault, err := keycustody.Open(path)
	if err != nil {
		return err
	}
	if vault.State() != keycustody.StateLocked {
		_ = vault.Close()
		return ErrInvalidConfig
	}
	application.vault = vault
	return nil
}

// vaultState reports only whether the application owns a locked or unlocked
// Vault; no Vault, key bundle, or transaction handle is exposed.
func (application *Application) vaultState() (keycustody.State, bool) {
	if application == nil {
		return keycustody.StateLocked, false
	}
	application.mu.Lock()
	defer application.mu.Unlock()
	if application.vault == nil {
		return keycustody.StateLocked, false
	}
	return application.vault.State(), true
}

// Close cancels an active server, waits for its graceful shutdown, and closes
// the application-owned Vault. Repeated calls are safe.
func (application *Application) Close() error {
	if application == nil {
		return nil
	}
	application.closeMu.Lock()
	defer application.closeMu.Unlock()
	application.mu.Lock()
	if application.initializing {
		done := application.initializationDone
		application.mu.Unlock()
		<-done
		application.mu.Lock()
	}
	if application.closed {
		err := application.closeErr
		application.mu.Unlock()
		return err
	}
	application.closed = true
	cancel := application.runCancel
	done := application.runDone
	vault := application.vault
	syntheticRoot := application.syntheticRoot
	application.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	var err error
	if vault != nil {
		err = vault.Close()
	}
	if syntheticRoot != "" && !errors.Is(err, keycustody.ErrStoreLeaseBusy) {
		err = errors.Join(err, removeOwnedSyntheticDirectory(syntheticRoot, application.paths.DataDirectory))
	}
	application.mu.Lock()
	application.vault = nil
	application.closeErr = err
	application.mu.Unlock()
	return err
}

func validateAbsolutePath(path string) (string, error) {
	if path == "" || strings.ContainsRune(path, '\x00') || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", ErrInvalidPath
	}
	if invalidWindowsPath(path) {
		return "", ErrInvalidPath
	}
	root := filepath.Clean(filepath.VolumeName(path) + string(os.PathSeparator))
	if path == root {
		return "", ErrInvalidPath
	}
	if hasSymlinkComponent(path) {
		return "", ErrInvalidPath
	}
	return path, nil
}

func invalidWindowsPath(path string) bool {
	if runtime.GOOS != "windows" {
		return false
	}
	if strings.HasPrefix(path, `\\?\`) || strings.HasPrefix(path, `\\.\`) {
		return true
	}
	components := strings.Split(strings.Trim(strings.TrimPrefix(path, filepath.VolumeName(path)), string(os.PathSeparator)), string(os.PathSeparator))
	for _, component := range components {
		if strings.ContainsRune(component, ':') || strings.TrimRight(component, ". ") != component {
			return true
		}
		device := strings.ToUpper(strings.SplitN(component, ".", 2)[0])
		switch device {
		case "CON", "PRN", "AUX", "NUL":
			return true
		}
		if len(device) == 4 && (strings.HasPrefix(device, "COM") || strings.HasPrefix(device, "LPT")) && device[3] >= '1' && device[3] <= '9' {
			return true
		}
	}
	return false
}

func hasSymlinkComponent(path string) bool {
	volume := filepath.VolumeName(path)
	remainder := strings.TrimPrefix(path, volume)
	root := volume + string(os.PathSeparator)
	current := filepath.Clean(root)
	for _, component := range strings.Split(strings.Trim(remainder, string(os.PathSeparator)), string(os.PathSeparator)) {
		if component == "" {
			continue
		}
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			return false
		}
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return true
		}
	}
	return false
}

func pathContains(parent, candidate string) bool {
	if runtime.GOOS == "windows" {
		parent = strings.ToLower(parent)
		candidate = strings.ToLower(candidate)
	}
	relative, err := filepath.Rel(parent, candidate)
	if err != nil {
		return false
	}
	return relative == "." || (relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator)))
}

func isLoopbackAddress(address string) bool {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func isSyntheticAddress(address string) bool {
	host, _, err := net.SplitHostPort(address)
	return err == nil && host == "127.0.0.1" && isLoopbackAddress(address)
}

func isGeneratedSyntheticInstallation(path string) bool {
	tempDirectory, err := filepath.Abs(os.TempDir())
	if err != nil {
		return false
	}
	tempDirectory = filepath.Clean(tempDirectory)
	root := filepath.Dir(path)
	if filepath.Base(root) == "" || !strings.HasPrefix(filepath.Base(root), syntheticDirectoryPrefix) || !pathEqual(filepath.Dir(root), tempDirectory) {
		return false
	}
	rootInfo, err := os.Lstat(root)
	if err != nil || !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		return false
	}
	markerInfo, err := os.Lstat(filepath.Join(root, syntheticMarkerFilename))
	return err == nil && markerInfo.Mode().IsRegular() && markerInfo.Mode()&os.ModeSymlink == 0
}

func pathEqual(left, right string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(left, right)
	}
	return left == right
}
