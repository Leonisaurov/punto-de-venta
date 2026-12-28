package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"github.com/Leonisaurov/punto-de-venta/internal/keycustody"
)

func TestResolvePathsUsesExecutableDirectoryWithoutCreatingFiles(t *testing.T) {
	root := t.TempDir()
	executableDirectory := filepath.Join(root, "portable app")
	if err := os.Mkdir(executableDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(executableDirectory, "punto.exe")

	paths, err := ResolvePaths(executable, "")
	if err != nil {
		t.Fatalf("resolve default data directory: %v", err)
	}
	if want := filepath.Join(executableDirectory, "data"); paths.DataDirectory != want {
		t.Fatalf("default data directory = %q, want %q", paths.DataDirectory, want)
	}
	if _, err := os.Lstat(paths.DataDirectory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("path resolution created or changed the data directory: %v", err)
	}
}

func TestResolvePathsUsesExplicitAbsoluteDirectory(t *testing.T) {
	root := t.TempDir()
	executable := filepath.Join(root, "bin", "punto")
	custom := filepath.Join(root, "custom data", "installation")

	paths, err := ResolvePaths(executable, custom)
	if err != nil {
		t.Fatalf("resolve explicit data directory: %v", err)
	}
	if paths.DataDirectory != custom {
		t.Fatalf("explicit data directory = %q, want %q", paths.DataDirectory, custom)
	}
	if _, err := os.Lstat(custom); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("path resolution created the custom directory: %v", err)
	}
}

func TestResolvePathsRejectsUnsafeInputs(t *testing.T) {
	root := t.TempDir()
	executable := filepath.Join(root, "punto")
	filesystemRoot := string(os.PathSeparator)
	if volume := filepath.VolumeName(executable); volume != "" {
		filesystemRoot = volume + string(os.PathSeparator)
	}
	unclean := root + string(os.PathSeparator) + ".." + string(os.PathSeparator) + "outside"
	tests := []struct {
		name       string
		executable string
		data       string
	}{
		{name: "relative executable", executable: "punto"},
		{name: "relative custom directory", executable: executable, data: "data"},
		{name: "filesystem root", executable: executable, data: filesystemRoot},
		{name: "unclean custom directory", executable: executable, data: unclean},
		{name: "empty executable", data: ""},
		{name: "nul byte", executable: executable, data: "\x00"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := ResolvePaths(test.executable, test.data); !errors.Is(err, ErrInvalidPath) {
				t.Fatalf("ResolvePaths error = %v, want ErrInvalidPath", err)
			}
		})
	}
	if runtime.GOOS == "windows" {
		for _, name := range []string{"CON", "directory."} {
			if _, err := ResolvePaths(executable, filepath.Join(root, name)); !errors.Is(err, ErrInvalidPath) {
				t.Errorf("Windows reserved path %q error = %v, want ErrInvalidPath", name, err)
			}
		}
	}
}

func TestSyntheticAndPersistentPathsMustNotOverlap(t *testing.T) {
	root := t.TempDir()
	persistent := filepath.Join(root, "data")
	tests := []struct {
		name      string
		synthetic string
		wantError bool
	}{
		{name: "separate sibling", synthetic: filepath.Join(root, "synthetic")},
		{name: "same path", synthetic: persistent, wantError: true},
		{name: "synthetic inside persistent", synthetic: filepath.Join(persistent, "demo"), wantError: true},
		{name: "persistent inside synthetic", synthetic: root, wantError: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateSyntheticSeparation(persistent, test.synthetic)
			if test.wantError && !errors.Is(err, ErrPathOverlap) {
				t.Fatalf("separation error = %v, want ErrPathOverlap", err)
			}
			if !test.wantError && err != nil {
				t.Fatalf("unexpected separation error: %v", err)
			}
		})
	}
	if runtime.GOOS == "windows" {
		if err := ValidateSyntheticSeparation(persistent, filepath.Join(root, "DATA", "demo")); !errors.Is(err, ErrPathOverlap) {
			t.Fatalf("Windows case-insensitive overlap error = %v, want ErrPathOverlap", err)
		}
	}
}

func TestComposeRejectsInvalidAndUnavailableModes(t *testing.T) {
	root := t.TempDir()
	config := Config{
		ListenAddress:  "127.0.0.1:8080",
		Version:        "synthetic-test",
		ExecutablePath: filepath.Join(root, "punto"),
	}
	tests := []struct {
		name string
		mode Mode
		want error
	}{
		{name: "unspecified", mode: Mode(""), want: ErrInvalidMode},
		{name: "unknown", mode: Mode("staging"), want: ErrInvalidMode},
		{name: "production remains unavailable", mode: ModeProduction, want: ErrModeUnavailable},
		{name: "real data remains unavailable", mode: ModeRealData, want: ErrModeUnavailable},
		{name: "persistent mode remains unavailable", mode: ModePersistent, want: ErrModeUnavailable},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			candidate := config
			candidate.Mode = test.mode
			if _, err := Compose(candidate); !errors.Is(err, test.want) {
				t.Fatalf("Compose error = %v, want %v", err, test.want)
			}
		})
	}
}

func TestDemoRejectsPersistentDataDirectoryAndNonLoopbackListen(t *testing.T) {
	root := t.TempDir()
	config := demoConfig(filepath.Join(root, "punto"))
	config.DataDirectory = filepath.Join(root, "persistent")
	if _, err := Compose(config); !errors.Is(err, ErrDemoDataDirectory) {
		t.Fatalf("demo persistent data directory error = %v, want ErrDemoDataDirectory", err)
	}

	config = demoConfig(filepath.Join(root, "punto"))
	config.ListenAddress = "0.0.0.0:8080"
	if _, err := Compose(config); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("non-loopback demo address error = %v, want ErrInvalidConfig", err)
	}
}

func TestDemoCompositionDoesNotCreateUnlockOrChangePersistentInstallation(t *testing.T) {
	root := t.TempDir()
	executableDirectory := filepath.Join(root, "application")
	if err := os.Mkdir(executableDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	config := demoConfig(filepath.Join(executableDirectory, "punto"))
	persistentDirectory := filepath.Join(executableDirectory, "data")
	vault, _, err := keycustody.Initialize(context.Background(), persistentDirectory, "synthetic owner passphrase")
	if err != nil {
		t.Fatalf("initialize synthetic persistent fixture: %v", err)
	}
	if err := vault.Close(); err != nil {
		t.Fatalf("close synthetic fixture: %v", err)
	}
	before := snapshotFiles(t, persistentDirectory)

	application, err := Compose(config)
	if err != nil {
		t.Fatalf("compose demo application: %v", err)
	}
	if _, attached := application.vaultState(); attached {
		t.Fatal("demo startup implicitly constructed or unlocked a Vault")
	}
	if after := snapshotFiles(t, persistentDirectory); !reflect.DeepEqual(after, before) {
		t.Fatal("demo startup changed files in the persistent installation")
	}
	if err := application.Close(); err != nil {
		t.Fatalf("close demo application: %v", err)
	}
}

func TestDemoCompositionDoesNotCreatePersistentDataDirectory(t *testing.T) {
	root := t.TempDir()
	executableDirectory := filepath.Join(root, "application")
	if err := os.Mkdir(executableDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	application, err := Compose(demoConfig(filepath.Join(executableDirectory, "punto")))
	if err != nil {
		t.Fatalf("compose demo application: %v", err)
	}
	defer application.Close()

	if _, err := os.Lstat(filepath.Join(executableDirectory, "data")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("demo startup created the persistent data directory: %v", err)
	}
}

func TestRunHonorsCancellationAndCloseIsTerminal(t *testing.T) {
	config := demoConfig(filepath.Join(t.TempDir(), "punto"))
	config.ListenAddress = "127.0.0.1:0"
	application, err := Compose(config)
	if err != nil {
		t.Fatalf("compose demo application: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := application.Run(ctx); err != nil {
		t.Fatalf("run with cancelled context: %v", err)
	}
	if err := application.Close(); err != nil {
		t.Fatalf("close application: %v", err)
	}
	if err := application.Run(context.Background()); !errors.Is(err, ErrApplicationClosed) {
		t.Fatalf("run after close error = %v, want ErrApplicationClosed", err)
	}
}

func TestApplicationExplicitlyAttachesLockedSyntheticVaultAndCloses(t *testing.T) {
	root := t.TempDir()
	config := demoConfig(filepath.Join(root, "app", "punto"))
	fixtureDirectory := newSyntheticInstallation(t)
	vault, _, err := keycustody.Initialize(context.Background(), fixtureDirectory, "synthetic owner passphrase")
	if err != nil {
		t.Fatalf("initialize synthetic fixture: %v", err)
	}
	if err := vault.Close(); err != nil {
		t.Fatalf("close initialized fixture: %v", err)
	}
	before := snapshotFiles(t, fixtureDirectory)

	application, err := Compose(config)
	if err != nil {
		t.Fatalf("compose demo application: %v", err)
	}
	if err := application.openSyntheticVault(fixtureDirectory); err != nil {
		t.Fatalf("explicitly construct locked synthetic Vault: %v", err)
	}
	if state, attached := application.vaultState(); !attached || state != keycustody.StateLocked {
		t.Fatalf("attached Vault state = %v, attached = %t; want locked and attached", state, attached)
	}
	if after := snapshotFiles(t, fixtureDirectory); !reflect.DeepEqual(after, before) {
		t.Fatal("constructing a locked Vault changed synthetic installation files")
	}
	if err := application.Close(); err != nil {
		t.Fatalf("close application and owned Vault: %v", err)
	}
	if _, attached := application.vaultState(); attached {
		t.Fatal("application retained its Vault after Close")
	}
	if err := application.Close(); err != nil {
		t.Fatalf("repeated application close: %v", err)
	}
	if err := application.openSyntheticVault(fixtureDirectory); !errors.Is(err, ErrApplicationClosed) {
		t.Fatalf("attach after close error = %v, want ErrApplicationClosed", err)
	}
}

func TestDemoCannotAdoptArbitraryPersistentInstallationAsSynthetic(t *testing.T) {
	root := t.TempDir()
	config := demoConfig(filepath.Join(root, "app", "punto"))
	application, err := Compose(config)
	if err != nil {
		t.Fatalf("compose demo application: %v", err)
	}
	defer application.Close()

	persistentDirectory := filepath.Join(root, "existing-installation")
	if err := os.MkdirAll(filepath.Dir(persistentDirectory), 0o700); err != nil {
		t.Fatal(err)
	}
	vault, _, err := keycustody.Initialize(context.Background(), persistentDirectory, "synthetic owner passphrase")
	if err != nil {
		t.Fatalf("initialize isolated test installation: %v", err)
	}
	if err := vault.Close(); err != nil {
		t.Fatalf("close test installation: %v", err)
	}
	if err := application.openSyntheticVault(persistentDirectory); !errors.Is(err, ErrUnsafeSyntheticPath) {
		t.Fatalf("adopt existing persistent installation error = %v, want ErrUnsafeSyntheticPath", err)
	}
}

func demoConfig(executable string) Config {
	return Config{
		Mode:           ModeDemo,
		ListenAddress:  "127.0.0.1:8080",
		Version:        "synthetic-test",
		ExecutablePath: executable,
	}
}

func newSyntheticInstallation(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("", syntheticDirectoryPrefix)
	if err != nil {
		t.Fatalf("create generated synthetic root: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	marker, err := os.OpenFile(filepath.Join(root, syntheticMarkerFilename), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("mark synthetic fixture root: %v", err)
	}
	if err := marker.Close(); err != nil {
		t.Fatalf("close synthetic fixture marker: %v", err)
	}
	return filepath.Join(root, "installation")
}

func snapshotFiles(t *testing.T, root string) map[string][]byte {
	t.Helper()
	files := make(map[string][]byte)
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		contents, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[relative] = contents
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot synthetic fixture: %v", err)
	}
	return files
}
