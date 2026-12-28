package backup_test

import (
	"database/sql"
	"errors"
	"fmt"
	"math/rand"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Leonisaurov/punto-de-venta/experiments/sqlite-encryption/keyenvelope"
	sqlite3 "github.com/ncruces/go-sqlite3"
)

const (
	performanceRows       = 10_000
	performancePayloadLen = 256
	performanceRepeats    = 3
)

type profileSample struct {
	startup         time.Duration
	sequentialP50   time.Duration
	sequentialP95   time.Duration
	commitP50       time.Duration
	commitP95       time.Duration
	randomReadP50   time.Duration
	randomReadP95   time.Duration
	backup          time.Duration
	restore         time.Duration
	rollbackJournal int64
	walBytes        int64
	databaseBytes   int64
	backupBytes     int64
}

func TestBoundedStoragePerformance(t *testing.T) {
	if os.Getenv("PVD_RUN_PERFORMANCE") != "1" {
		t.Skip("bounded comparative performance runs only in explicit hosted CI")
	}
	profile := os.Getenv("PVD_STORAGE_PROFILE")
	if profile != "plain" && profile != "adiantum" {
		t.Fatalf("unknown storage profile %q", profile)
	}
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Fatalf("performance profile requires the same hosted Linux amd64 runner, got %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	if _, err := runProfileSample(t, t.TempDir(), profile, 0); err != nil {
		t.Fatalf("bounded performance warmup: %v", err)
	}
	samples := make([]profileSample, 0, performanceRepeats)
	for repeat := 0; repeat < performanceRepeats; repeat++ {
		sample, err := runProfileSample(t, t.TempDir(), profile, int64(repeat+1))
		if err != nil {
			t.Fatalf("bounded performance sample %d: %v", repeat+1, err)
		}
		samples = append(samples, sample)
		t.Logf("PERF_RAW profile=%s repeat=%d db_bytes=%d backup_bytes=%d rollback_journal_bytes=%d wal_bytes=%d startup=%s sequential_op_p50=%s sequential_op_p95=%s commit_p50=%s commit_p95=%s random_read_p50=%s random_read_p95=%s backup=%s backup_mib_s=%.3f restore=%s restore_mib_s=%.3f",
			profile, repeat+1, sample.databaseBytes, sample.backupBytes, sample.rollbackJournal, sample.walBytes,
			sample.startup, sample.sequentialP50, sample.sequentialP95, sample.commitP50, sample.commitP95,
			sample.randomReadP50, sample.randomReadP95, sample.backup, mibPerSecond(sample.backupBytes, sample.backup),
			sample.restore, mibPerSecond(sample.backupBytes, sample.restore))
	}
	logProfileSummary(t, profile, samples)
}

func TestBoundedKeyEnvelopePerformance(t *testing.T) {
	if os.Getenv("PVD_RUN_PERFORMANCE") != "1" {
		t.Skip("bounded key-envelope measurements run only in explicit hosted CI")
	}
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Fatalf("key-envelope measurements require hosted Linux amd64, got %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	bundle, err := keyenvelope.Generate()
	if err != nil {
		t.Fatal("generate synthetic performance keys")
	}
	defer bundle.Clear()
	const passphrase = "synthetic-performance-owner-passphrase"
	if _, err := keyenvelope.Seal(bundle, passphrase); err != nil {
		t.Fatalf("key-envelope warmup: %v", err)
	}

	sealSamples := make([]time.Duration, 0, performanceRepeats)
	unlockSamples := make([]time.Duration, 0, performanceRepeats)
	for repeat := 0; repeat < performanceRepeats; repeat++ {
		started := time.Now()
		envelope, err := keyenvelope.Seal(bundle, passphrase)
		sealSamples = append(sealSamples, time.Since(started))
		if err != nil {
			t.Fatalf("seal performance sample %d: %v", repeat+1, err)
		}
		started = time.Now()
		opened, err := keyenvelope.Open(envelope, passphrase)
		unlockSamples = append(unlockSamples, time.Since(started))
		if err != nil {
			t.Fatalf("unlock performance sample %d: %v", repeat+1, err)
		}
		if opened.DatabaseKey != bundle.DatabaseKey || opened.BackupAuthenticationKey != bundle.BackupAuthenticationKey {
			opened.Clear()
			t.Fatal("performance envelope changed synthetic key material")
		}
		opened.Clear()
	}
	logDurationSummary(t, "age_scrypt_2^16_seal", sealSamples)
	logDurationSummary(t, "age_scrypt_2^16_unlock", unlockSamples)
}

func runProfileSample(t *testing.T, root, profile string, seed int64) (profileSample, error) {
	t.Helper()
	defer os.RemoveAll(root)
	var sample profileSample
	databasePath := filepath.Join(root, "profile.sqlite")
	var keys keyenvelope.Bundle
	if profile == "adiantum" {
		var err error
		keys, err = keyenvelope.Generate()
		if err != nil {
			return sample, err
		}
		defer keys.Clear()
	}
	dsn := profileDataSourceName(databasePath, profile, keys.DatabaseKey[:], "rwc")
	initial, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return sample, err
	}
	initial.SetMaxOpenConns(1)
	if err := initial.Ping(); err != nil {
		initial.Close()
		return sample, err
	}
	if err := initial.Close(); err != nil {
		return sample, err
	}
	started := time.Now()
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return sample, err
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return sample, err
	}
	var one int
	if err := db.QueryRow(`SELECT 1`).Scan(&one); err != nil || one != 1 {
		db.Close()
		return sample, fmt.Errorf("first database query failed: %v", err)
	}
	sample.startup = time.Since(started)
	if err := configureDurability(db); err != nil {
		db.Close()
		return sample, err
	}
	if _, err := db.Exec(`CREATE TABLE perf_records (id INTEGER PRIMARY KEY, payload TEXT NOT NULL)`); err != nil {
		db.Close()
		return sample, err
	}
	sequentialOps, commits, err := insertSequentialRows(db)
	if err != nil {
		db.Close()
		return sample, err
	}
	sample.sequentialP50, sample.sequentialP95 = percentiles(sequentialOps)
	sample.commitP50, sample.commitP95 = percentiles(commits)
	if err := measureRollbackJournal(db, databasePath, &sample); err != nil {
		db.Close()
		return sample, err
	}
	if err := measureWALAndRandomReads(db, databasePath, seed, &sample); err != nil {
		db.Close()
		return sample, err
	}
	if _, err := db.Exec(`PRAGMA wal_checkpoint(FULL)`); err != nil {
		db.Close()
		return sample, err
	}
	if err := db.Close(); err != nil {
		return sample, err
	}
	info, err := os.Stat(databasePath)
	if err != nil {
		return sample, err
	}
	sample.databaseBytes = info.Size()
	backupPath := filepath.Join(root, "profile-backup.sqlite")
	backupKey := keys.DatabaseKey[:]
	if profile == "adiantum" {
		backupKeys, err := keyenvelope.Generate()
		if err != nil {
			return sample, err
		}
		defer backupKeys.Clear()
		backupKey = backupKeys.DatabaseKey[:]
	}
	source, err := sqlite3.Open(profileDataSourceName(databasePath, profile, keys.DatabaseKey[:], "rw"))
	if err != nil {
		return sample, err
	}
	started = time.Now()
	err = source.Backup("main", profileDataSourceName(backupPath, profile, backupKey, "rwc"))
	sample.backup = time.Since(started)
	closeErr := source.Close()
	if err != nil || closeErr != nil {
		return sample, fmt.Errorf("online backup failed: %v", err)
	}
	backupInfo, err := os.Stat(backupPath)
	if err != nil {
		return sample, err
	}
	sample.backupBytes = backupInfo.Size()
	restoredPath := filepath.Join(root, "profile-restored.sqlite")
	restoredKey := backupKey
	if profile == "adiantum" {
		restoredKeys, err := keyenvelope.Generate()
		if err != nil {
			return sample, err
		}
		defer restoredKeys.Clear()
		restoredKey = restoredKeys.DatabaseKey[:]
	}
	restored, err := sqlite3.Open(profileDataSourceName(restoredPath, profile, restoredKey, "rwc"))
	if err != nil {
		return sample, err
	}
	started = time.Now()
	err = restored.Restore("main", profileDataSourceName(backupPath, profile, backupKey, "ro"))
	sample.restore = time.Since(started)
	closeErr = restored.Close()
	if err != nil || closeErr != nil {
		return sample, fmt.Errorf("online restore failed: %v", err)
	}
	check, err := sql.Open("sqlite3", profileDataSourceName(restoredPath, profile, restoredKey, "rw"))
	if err != nil {
		return sample, err
	}
	defer check.Close()
	var count int
	if err := check.QueryRow(`SELECT COUNT(*) FROM perf_records`).Scan(&count); err != nil || count != performanceRows {
		return sample, fmt.Errorf("restored synthetic row count %d: %v", count, err)
	}
	var integrity string
	if err := check.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil || integrity != "ok" {
		return sample, fmt.Errorf("restored integrity check %q: %v", integrity, err)
	}
	return sample, nil
}

func configureDurability(db *sql.DB) error {
	var mode string
	if err := db.QueryRow(`PRAGMA journal_mode=DELETE`).Scan(&mode); err != nil || !strings.EqualFold(mode, "delete") {
		return fmt.Errorf("select DELETE journal mode: %v", err)
	}
	if _, err := db.Exec(`PRAGMA synchronous=FULL`); err != nil {
		return fmt.Errorf("select FULL synchronous mode: %v", err)
	}
	var synchronous int
	if err := db.QueryRow(`PRAGMA synchronous`).Scan(&synchronous); err != nil || synchronous != 2 {
		return fmt.Errorf("synchronous mode is %d, want FULL (2): %v", synchronous, err)
	}
	return nil
}

func insertSequentialRows(db *sql.DB) ([]time.Duration, []time.Duration, error) {
	operations := make([]time.Duration, 0, performanceRows)
	commits := make([]time.Duration, 0, performanceRows/100)
	payload := strings.Repeat("s", performancePayloadLen-8)
	for first := 1; first <= performanceRows; first += 100 {
		transaction, err := db.Begin()
		if err != nil {
			return nil, nil, err
		}
		statement, err := transaction.Prepare(`INSERT INTO perf_records (id, payload) VALUES (?, ?)`)
		if err != nil {
			transaction.Rollback()
			return nil, nil, err
		}
		last := first + 100
		if last > performanceRows+1 {
			last = performanceRows + 1
		}
		for id := first; id < last; id++ {
			value := fmt.Sprintf("%s%08d", payload, id)
			started := time.Now()
			_, err := statement.Exec(id, value)
			operations = append(operations, time.Since(started))
			if err != nil {
				statement.Close()
				transaction.Rollback()
				return nil, nil, err
			}
		}
		if err := statement.Close(); err != nil {
			transaction.Rollback()
			return nil, nil, err
		}
		started := time.Now()
		if err := transaction.Commit(); err != nil {
			return nil, nil, err
		}
		commits = append(commits, time.Since(started))
	}
	return operations, commits, nil
}

func measureRollbackJournal(db *sql.DB, path string, sample *profileSample) error {
	if _, err := db.Exec(`PRAGMA cache_size=1`); err != nil {
		return err
	}
	transaction, err := db.Begin()
	if err != nil {
		return err
	}
	for id := 1; id <= 500; id++ {
		if _, err := transaction.Exec(`UPDATE perf_records SET payload=? WHERE id=?`, fmt.Sprintf("journal-%08d", id), id); err != nil {
			transaction.Rollback()
			return err
		}
	}
	info, err := os.Stat(path + "-journal")
	if err != nil || info.Size() == 0 {
		transaction.Rollback()
		return errors.New("rollback-journal workload did not produce observable nonempty bytes")
	}
	sample.rollbackJournal = info.Size()
	if err := transaction.Rollback(); err != nil {
		return err
	}
	return nil
}

func measureWALAndRandomReads(db *sql.DB, path string, seed int64, sample *profileSample) error {
	var mode string
	if err := db.QueryRow(`PRAGMA journal_mode=WAL`).Scan(&mode); err != nil || !strings.EqualFold(mode, "wal") {
		return fmt.Errorf("select WAL mode: %v", err)
	}
	if _, err := db.Exec(`PRAGMA synchronous=FULL`); err != nil {
		return err
	}
	if _, err := db.Exec(`PRAGMA wal_autocheckpoint=0`); err != nil {
		return err
	}
	transaction, err := db.Begin()
	if err != nil {
		return err
	}
	for id := 1; id <= 500; id++ {
		if _, err := transaction.Exec(`UPDATE perf_records SET payload=? WHERE id=?`, fmt.Sprintf("wal-%08d", id), id); err != nil {
			transaction.Rollback()
			return err
		}
	}
	if err := transaction.Commit(); err != nil {
		return err
	}
	info, err := os.Stat(path + "-wal")
	if err != nil || info.Size() == 0 {
		return errors.New("WAL workload did not produce observable nonempty bytes")
	}
	sample.walBytes = info.Size()
	random := rand.New(rand.NewSource(seed + 42))
	reads := make([]time.Duration, 0, 500)
	var value string
	for read := 0; read < cap(reads); read++ {
		id := random.Intn(performanceRows) + 1
		started := time.Now()
		if err := db.QueryRow(`SELECT payload FROM perf_records WHERE id=?`, id).Scan(&value); err != nil {
			return err
		}
		reads = append(reads, time.Since(started))
	}
	sample.randomReadP50, sample.randomReadP95 = percentiles(reads)
	return nil
}

func profileDataSourceName(path, profile string, key []byte, mode string) string {
	if profile == "adiantum" {
		return dataSourceName(path, key, mode)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		panic("performance fixture path must be absolute")
	}
	query := url.Values{}
	query.Set("mode", mode)
	uri := url.URL{Scheme: "file", RawQuery: query.Encode()}
	uriPath := filepath.ToSlash(absolute)
	if runtime.GOOS == "windows" {
		uri.Opaque = uriPath
	} else {
		uri.Path = uriPath
	}
	return uri.String()
}

func percentiles(samples []time.Duration) (time.Duration, time.Duration) {
	ordered := append([]time.Duration(nil), samples...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i] < ordered[j] })
	if len(ordered) == 0 {
		return 0, 0
	}
	median := ordered[(len(ordered)-1)/2]
	p95 := ordered[(95*len(ordered)+99)/100-1]
	return median, p95
}

func logProfileSummary(t *testing.T, profile string, samples []profileSample) {
	t.Helper()
	startup := make([]time.Duration, 0, len(samples))
	sequentialP50 := make([]time.Duration, 0, len(samples))
	sequentialP95 := make([]time.Duration, 0, len(samples))
	commitP50 := make([]time.Duration, 0, len(samples))
	commitP95 := make([]time.Duration, 0, len(samples))
	randomP50 := make([]time.Duration, 0, len(samples))
	randomP95 := make([]time.Duration, 0, len(samples))
	backup := make([]time.Duration, 0, len(samples))
	restore := make([]time.Duration, 0, len(samples))
	for _, sample := range samples {
		startup = append(startup, sample.startup)
		sequentialP50 = append(sequentialP50, sample.sequentialP50)
		sequentialP95 = append(sequentialP95, sample.sequentialP95)
		commitP50 = append(commitP50, sample.commitP50)
		commitP95 = append(commitP95, sample.commitP95)
		randomP50 = append(randomP50, sample.randomReadP50)
		randomP95 = append(randomP95, sample.randomReadP95)
		backup = append(backup, sample.backup)
		restore = append(restore, sample.restore)
	}
	for name, values := range map[string][]time.Duration{
		"startup_to_first_query": startup, "sequential_operation_p50": sequentialP50,
		"sequential_operation_p95": sequentialP95, "commit_p50": commitP50, "commit_p95": commitP95,
		"random_read_p50": randomP50, "random_read_p95": randomP95,
		"online_backup": backup, "online_restore": restore,
	} {
		logDurationSummary(t, profile+"_"+name, values)
	}
}

func logDurationSummary(t *testing.T, label string, samples []time.Duration) {
	t.Helper()
	median, p95 := percentiles(samples)
	t.Logf("PERF_SUMMARY metric=%s raw_samples=%v median=%s p95=%s", label, samples, median, p95)
}

func mibPerSecond(bytes int64, elapsed time.Duration) float64 {
	if elapsed <= 0 {
		return 0
	}
	return float64(bytes) / (1024 * 1024) / elapsed.Seconds()
}
