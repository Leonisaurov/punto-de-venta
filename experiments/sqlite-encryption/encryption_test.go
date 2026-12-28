package encryption_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	sqlite3 "github.com/ncruces/go-sqlite3"
	_ "github.com/ncruces/go-sqlite3/driver"
	_ "github.com/ncruces/go-sqlite3/vfs/adiantum"
)

const sentinel = "PVD-SYNTHETIC-ENCRYPTION-SENTINEL-7c9f14b2"

func TestMain(m *testing.M) {
	fmt.Printf("TEST_PROCESS GOOS=%s GOARCH=%s\n", runtime.GOOS, runtime.GOARCH)
	if os.Getenv("PVD_SQLITE_INTERRUPTED_WRITER") == "1" {
		os.Exit(runInterruptedWriter())
	}
	os.Exit(m.Run())
}

func runInterruptedWriter() int {
	fail := func(format string, args ...any) int {
		fmt.Fprintf(os.Stderr, format+"\n", args...)
		return 1
	}
	encodedKey, err := io.ReadAll(os.Stdin)
	if err != nil {
		return fail("read ephemeral writer key from stdin: %v", err)
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(encodedKey)))
	if err != nil {
		return fail("decode ephemeral writer key")
	}
	path := os.Getenv("PVD_SQLITE_WRITER_DB")
	readyPath := os.Getenv("PVD_SQLITE_WRITER_READY")
	expectedHash, err := hex.DecodeString(os.Getenv("PVD_SQLITE_WRITER_ORIGINAL_SHA256"))
	if err != nil || len(expectedHash) != sha256.Size || path == "" || readyPath == "" {
		return fail("writer recovery helper received incomplete fixture metadata")
	}
	db, err := sql.Open("sqlite3", dataSourceName(path, key, "rw"))
	if err != nil {
		return fail("open encrypted writer fixture: %v", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		return fail("connect encrypted writer fixture: %v", err)
	}
	var mode string
	if err := db.QueryRow(`PRAGMA journal_mode=DELETE`).Scan(&mode); err != nil || !strings.EqualFold(mode, "delete") {
		return fail("select rollback journal mode: %v", err)
	}
	for _, pragma := range []string{`PRAGMA synchronous=FULL`, `PRAGMA cache_size=1`, `PRAGMA cache_spill=ON`} {
		if _, err := db.Exec(pragma); err != nil {
			return fail("configure controlled writer durability: %v", err)
		}
	}
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		return fail("begin uncommitted writer transaction: %v", err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE records SET payload=? WHERE id=1`, "uncommitted-"+strings.Repeat("u", 2*1024*1024)); err != nil {
		return fail("write controlled uncommitted payload: %v", err)
	}
	journal, err := os.ReadFile(path + "-journal")
	if err != nil || len(journal) == 0 {
		return fail("writer did not create a nonempty rollback journal: %v", err)
	}
	if bytes.Contains(journal, []byte(sentinel)) {
		return fail("synthetic plaintext sentinel appeared in the rollback journal")
	}
	currentFile, err := os.ReadFile(path)
	if err != nil {
		return fail("read database during uncommitted write: %v", err)
	}
	currentHash := sha256.Sum256(currentFile)
	if bytes.Equal(currentHash[:], expectedHash) {
		return fail("uncommitted writer did not spill modified database pages to disk")
	}
	if err := os.WriteFile(readyPath, []byte("ready"), 0o600); err != nil {
		return fail("signal writer readiness: %v", err)
	}
	for {
		time.Sleep(time.Hour)
	}
}

func TestEncryptedTransactionsReopenAndIntegrity(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(root, "primary.sqlite")
	key := newKey(t)
	db := openDatabase(t, dbPath, key, "rwc")
	defer db.Close()

	if _, err := db.Exec(`CREATE TABLE records (id INTEGER PRIMARY KEY, payload TEXT NOT NULL)`); err != nil {
		t.Fatalf("create encrypted schema: %v", err)
	}

	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("begin commit transaction: %v", err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO records (payload) VALUES (?)`, sentinel); err != nil {
		t.Fatalf("insert synthetic record: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit synthetic record: %v", err)
	}

	tx, err = db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("begin rollback transaction: %v", err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO records (payload) VALUES (?)`, "rolled-back synthetic record"); err != nil {
		t.Fatalf("insert rollback record: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback synthetic record: %v", err)
	}

	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM records`).Scan(&count); err != nil {
		t.Fatalf("read committed records: %v", err)
	}
	if count != 1 {
		t.Fatalf("record count after rollback = %d, want 1", count)
	}

	// Hold two database/sql connections at once so the pool must supply distinct
	// SQLite connections rather than reusing one sequentially.
	db.SetMaxOpenConns(2)
	first, err := db.Conn(context.Background())
	if err != nil {
		t.Fatalf("reserve first connection: %v", err)
	}
	second, err := db.Conn(context.Background())
	if err != nil {
		first.Close()
		t.Fatalf("reserve second connection: %v", err)
	}
	var firstRaw, secondRaw any
	if err := first.Raw(func(raw any) error { firstRaw = raw; return nil }); err != nil {
		t.Fatalf("inspect first controlled connection: %v", err)
	}
	if err := second.Raw(func(raw any) error { secondRaw = raw; return nil }); err != nil {
		second.Close()
		first.Close()
		t.Fatalf("inspect second controlled connection: %v", err)
	}
	if firstRaw == nil || secondRaw == nil {
		t.Fatal("driver returned a nil raw connection")
	}
	if firstRaw == secondRaw {
		t.Fatal("two reserved database/sql connections share one SQLite connection")
	}
	for i, conn := range []*sql.Conn{first, second} {
		var got string
		if err := conn.QueryRowContext(context.Background(), `SELECT payload FROM records WHERE id = 1`).Scan(&got); err != nil {
			t.Fatalf("read from controlled connection %d: %v", i+1, err)
		}
		if got != sentinel {
			t.Fatalf("controlled connection %d returned unexpected synthetic value", i+1)
		}
	}
	if err := second.Close(); err != nil {
		t.Fatalf("release second connection: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("release first connection: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close encrypted database: %v", err)
	}

	db = openDatabase(t, dbPath, key, "rw")
	defer db.Close()
	var got string
	if err := db.QueryRow(`SELECT payload FROM records WHERE id = 1`).Scan(&got); err != nil {
		t.Fatalf("read committed record after reopen: %v", err)
	}
	if got != sentinel {
		t.Fatal("reopened database returned unexpected synthetic value")
	}
	assertIntegrity(t, db)
	if err := db.Close(); err != nil {
		t.Fatalf("close reopened database: %v", err)
	}
	assertSentinelAbsent(t, artifactPaths(dbPath)...)
	assertEncryptedHeader(t, dbPath)
}

func TestWrongKeyReadFailsWithoutChangingDatabase(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(root, "wrong-key.sqlite")
	key := newKey(t)
	db := openDatabase(t, dbPath, key, "rwc")
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE records (id INTEGER PRIMARY KEY, payload TEXT NOT NULL)`); err != nil {
		t.Fatalf("create encrypted schema: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO records (payload) VALUES (?)`, sentinel); err != nil {
		t.Fatalf("insert synthetic record: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close database before wrong-key read: %v", err)
	}

	before := snapshotArtifacts(t, dbPath)
	wrongKey := newKey(t)
	wrongDB, err := sql.Open("sqlite3", dataSourceName(dbPath, wrongKey, "rw"))
	if err != nil {
		t.Fatalf("prepare no-create wrong-key connection: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	pingErr := wrongDB.PingContext(ctx)
	var count int
	readErr := wrongDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM records`).Scan(&count)
	closeErr := wrongDB.Close()
	if pingErr != nil {
		t.Fatalf("wrong-key connection did not reach the actual database-read phase: %v", pingErr)
	}
	if readErr == nil {
		t.Fatal("wrong key allowed an actual query to read the existing database")
	}
	if closeErr != nil {
		t.Fatalf("close wrong-key connection: %v", closeErr)
	}
	after := snapshotArtifacts(t, dbPath)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("failed wrong-key read changed an existing database artifact")
	}

	db = openDatabase(t, dbPath, key, "rw")
	defer db.Close()
	if err := db.QueryRow(`SELECT COUNT(*) FROM records`).Scan(&count); err != nil {
		t.Fatalf("read existing database with original key after wrong-key attempt: %v", err)
	}
	if count != 1 {
		t.Fatalf("record count after wrong-key attempt = %d, want 1", count)
	}
}

func TestWALFileIsNonemptyAndDoesNotContainSentinel(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(root, "wal.sqlite")
	db := openDatabase(t, dbPath, newKey(t), "rwc")
	defer db.Close()
	db.SetMaxOpenConns(1)

	var mode string
	if err := db.QueryRow(`PRAGMA journal_mode=WAL`).Scan(&mode); err != nil {
		t.Fatalf("enable WAL: %v", err)
	}
	if !strings.EqualFold(mode, "wal") {
		t.Fatalf("SQLite selected journal mode %q, want WAL", mode)
	}
	if _, err := db.Exec(`PRAGMA wal_autocheckpoint=0`); err != nil {
		t.Fatalf("disable automatic WAL checkpoint for inspection: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE records (id INTEGER PRIMARY KEY, payload TEXT NOT NULL)`); err != nil {
		t.Fatalf("create WAL database schema: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO records (payload) VALUES (?)`, sentinel+strings.Repeat("w", 8192)); err != nil {
		t.Fatalf("write WAL sentinel record: %v", err)
	}

	walPath := dbPath + "-wal"
	info, err := os.Stat(walPath)
	if err != nil {
		t.Fatalf("observe WAL file while database remains open: %v", err)
	}
	if info.Size() == 0 {
		t.Fatal("WAL file exists but is empty; it does not demonstrate persisted WAL content")
	}
	assertSentinelAbsent(t, artifactPaths(dbPath)...)
	if err := db.Close(); err != nil {
		t.Fatalf("close WAL database: %v", err)
	}
}

func TestRollbackJournalIsNonemptyAndDoesNotContainSentinel(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(root, "rollback.sqlite")
	key := newKey(t)
	db := openDatabase(t, dbPath, key, "rwc")
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE records (id INTEGER PRIMARY KEY, payload TEXT NOT NULL)`); err != nil {
		t.Fatalf("create rollback-journal schema: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO records (payload) VALUES (?)`, sentinel+strings.Repeat("o", 8192)); err != nil {
		t.Fatalf("write initial rollback-journal record: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close initial database: %v", err)
	}

	db = openDatabase(t, dbPath, key, "rw")
	defer db.Close()
	db.SetMaxOpenConns(1)
	var mode string
	if err := db.QueryRow(`PRAGMA journal_mode=DELETE`).Scan(&mode); err != nil {
		t.Fatalf("select rollback journal mode: %v", err)
	}
	if !strings.EqualFold(mode, "delete") {
		t.Fatalf("SQLite selected journal mode %q, want DELETE", mode)
	}
	if _, err := db.Exec(`PRAGMA cache_size=1`); err != nil {
		t.Fatalf("constrain test connection cache: %v", err)
	}
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("begin journal-producing transaction: %v", err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE records SET payload=? WHERE id=1`, "replacement synthetic payload"+strings.Repeat("n", 8192)); err != nil {
		tx.Rollback()
		t.Fatalf("update existing record in open transaction: %v", err)
	}
	journalPath := dbPath + "-journal"
	info, err := os.Stat(journalPath)
	if err != nil {
		tx.Rollback()
		t.Fatalf("observe rollback journal before transaction ends: %v", err)
	}
	if info.Size() == 0 {
		tx.Rollback()
		t.Fatal("rollback journal exists but is empty; it does not demonstrate journal content")
	}
	assertSentinelAbsent(t, journalPath)
	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback journal-producing transaction: %v", err)
	}
	var got string
	if err := db.QueryRow(`SELECT payload FROM records WHERE id=1`).Scan(&got); err != nil {
		t.Fatalf("read restored row after rollback: %v", err)
	}
	if !strings.HasPrefix(got, sentinel) {
		t.Fatal("rollback did not restore the original synthetic record")
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close rollback-journal database: %v", err)
	}
}

func TestOnlineEncryptedBackupAndRestore(t *testing.T) {
	root := t.TempDir()
	sourcePath := filepath.Join(root, "source.sqlite")
	backupPath := filepath.Join(root, "backup.sqlite")
	restoredPath := filepath.Join(root, "restored.sqlite")
	sourceKey := newKey(t)
	backupKey := newKey(t)
	restoredKey := newKey(t)

	source := openDatabase(t, sourcePath, sourceKey, "rwc")
	defer source.Close()
	if _, err := source.Exec(`CREATE TABLE records (id INTEGER PRIMARY KEY, payload TEXT NOT NULL)`); err != nil {
		t.Fatalf("create source schema: %v", err)
	}
	tx, err := source.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("begin source transaction: %v", err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO records (payload) VALUES (?)`, sentinel+strings.Repeat("b", 8192)); err != nil {
		tx.Rollback()
		t.Fatalf("insert source record: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit source record: %v", err)
	}
	if err := source.Close(); err != nil {
		t.Fatalf("close source before backup: %v", err)
	}

	sourceConn, err := sqlite3.Open(dataSourceName(sourcePath, sourceKey, "rw"))
	if err != nil {
		t.Fatalf("open source for SQLite online backup: %v", err)
	}
	defer sourceConn.Close()
	if err := sourceConn.Backup("main", dataSourceName(backupPath, backupKey, "rwc")); err != nil {
		sourceConn.Close()
		t.Fatalf("execute SQLite online backup through encrypted destination VFS: %v", err)
	}
	if err := sourceConn.Close(); err != nil {
		t.Fatalf("close online-backup source: %v", err)
	}
	if info, err := os.Stat(backupPath); err != nil || info.Size() == 0 {
		t.Fatalf("online backup did not produce a nonempty destination: stat error %v", err)
	}
	backup := openDatabase(t, backupPath, backupKey, "rw")
	assertRecordAndIntegrity(t, backup)
	if err := backup.Close(); err != nil {
		t.Fatalf("close verified backup: %v", err)
	}
	assertSentinelAbsent(t, artifactPaths(backupPath)...)
	assertEncryptedHeader(t, backupPath)
	assertWrongKeyReadFailsAndPreserves(t, backupPath, newKey(t))

	restoreConn, err := sqlite3.Open(dataSourceName(restoredPath, restoredKey, "rwc"))
	if err != nil {
		t.Fatalf("create fresh encrypted restore destination: %v", err)
	}
	defer restoreConn.Close()
	if err := restoreConn.Restore("main", dataSourceName(backupPath, backupKey, "ro")); err != nil {
		restoreConn.Close()
		t.Fatalf("restore using SQLite online backup API through independent encrypted VFS keys: %v", err)
	}
	if err := restoreConn.Close(); err != nil {
		t.Fatalf("close online-restore destination: %v", err)
	}

	restored := openDatabase(t, restoredPath, restoredKey, "rw")
	assertRecordAndIntegrity(t, restored)
	if err := restored.Close(); err != nil {
		t.Fatalf("close restored database: %v", err)
	}
	assertSentinelAbsent(t, artifactPaths(restoredPath)...)
	assertEncryptedHeader(t, restoredPath)
}

func TestTemporarySQLiteStorageIsObservedInPrivateDirectory(t *testing.T) {
	root := t.TempDir()
	tempDir := filepath.Join(root, "sqlite-temp")
	if err := os.Mkdir(tempDir, 0o700); err != nil {
		t.Fatalf("create private SQLite temporary directory: %v", err)
	}
	t.Setenv("TMPDIR", tempDir)
	t.Setenv("SQLITE_TMPDIR", tempDir)
	t.Setenv("TEMP", tempDir)
	t.Setenv("TMP", tempDir)
	previousWorkingDirectory, err := os.Getwd()
	if err != nil {
		t.Fatalf("read current working directory: %v", err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatalf("isolate SQLite temporary working directory: %v", err)
	}
	defer func() {
		if err := os.Chdir(previousWorkingDirectory); err != nil {
			t.Errorf("restore current working directory: %v", err)
		}
	}()
	dbPath := filepath.Join(root, "temp-workload.sqlite")
	db := openDatabase(t, dbPath, newKey(t), "rwc")
	db.SetMaxOpenConns(1)
	defer db.Close()
	if _, err := db.Exec(`PRAGMA temp_store=FILE`); err != nil {
		t.Fatalf("request file-backed temporary storage: %v", err)
	}
	var tempStore int
	if err := db.QueryRow(`PRAGMA temp_store`).Scan(&tempStore); err != nil {
		t.Fatalf("inspect selected temporary storage mode: %v", err)
	}
	if tempStore != 1 {
		t.Fatalf("SQLite selected temp_store=%d, want FILE (1)", tempStore)
	}
	if _, err := db.Exec(`PRAGMA temp.cache_size=1`); err != nil {
		t.Fatalf("set bounded temporary database cache: %v", err)
	}
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("begin temporary storage workload: %v", err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`CREATE TEMP TABLE temp_payload (value TEXT NOT NULL)`); err != nil {
		tx.Rollback()
		t.Fatalf("create temporary workload table: %v", err)
	}
	statement, err := tx.PrepareContext(context.Background(), `INSERT INTO temp_payload (value) VALUES (?)`)
	if err != nil {
		tx.Rollback()
		t.Fatalf("prepare temporary workload inserts: %v", err)
	}
	const rowCount = 256
	for i := 0; i < rowCount; i++ {
		value := fmt.Sprintf("%04d-%s", rowCount-i, strings.Repeat("t", 8192))
		if i == 0 {
			value = sentinel + strings.Repeat("t", 8192)
		}
		if _, err := statement.ExecContext(context.Background(), value); err != nil {
			statement.Close()
			tx.Rollback()
			t.Fatalf("insert temporary synthetic row %d: %v", i, err)
		}
	}
	if err := statement.Close(); err != nil {
		tx.Rollback()
		t.Fatalf("close temporary workload statement: %v", err)
	}
	rows, err := tx.QueryContext(context.Background(), `SELECT value FROM temp_payload ORDER BY value DESC`)
	if err != nil {
		tx.Rollback()
		t.Fatalf("sort temporary workload: %v", err)
	}
	totalBytes := 0
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			rows.Close()
			tx.Rollback()
			t.Fatalf("read sorted temporary workload: %v", err)
		}
		totalBytes += len(value)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		tx.Rollback()
		t.Fatalf("iterate sorted temporary workload: %v", err)
	}
	if err := rows.Close(); err != nil {
		tx.Rollback()
		t.Fatalf("close sorted temporary workload: %v", err)
	}
	if totalBytes < rowCount*8192 {
		tx.Rollback()
		t.Fatalf("temporary workload read %d bytes, below expected bound", totalBytes)
	}

	files := nonemptyTemporaryFiles(t, root, dbPath)
	if len(files) == 0 {
		t.Skip("No nonempty SQLite temporary file was observable in the isolated fixture after the forced FILE workload; temporary-file confidentiality remains unqualified.")
	} else {
		paths := make([]string, len(files))
		for i, path := range files {
			paths[i] = path
		}
		assertSentinelAbsent(t, paths...)
		t.Logf("Observed %d nonempty SQLite temporary file(s) in the private fixture directory; the synthetic sentinel was absent.", len(files))
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback temporary storage workload: %v", err)
	}
	assertSentinelAbsent(t, artifactPaths(dbPath)...)
}

func TestInterruptedWriterRecovery(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("controlled process-interruption recovery runs on hosted Linux only")
	}
	root := t.TempDir()
	dbPath := filepath.Join(root, "interrupted.sqlite")
	readyPath := filepath.Join(root, "writer-ready")
	key := newKey(t)
	db := openDatabase(t, dbPath, key, "rwc")
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE records (id INTEGER PRIMARY KEY, payload TEXT NOT NULL)`); err != nil {
		t.Fatalf("create recovery fixture schema: %v", err)
	}
	const originalPayload = sentinel + "-pre-interruption"
	if _, err := db.Exec(`INSERT INTO records (payload) VALUES (?)`, originalPayload); err != nil {
		t.Fatalf("write committed recovery fixture: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close recovery fixture before child writer: %v", err)
	}
	originalFile, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("read recovery fixture before child writer: %v", err)
	}
	originalHash := sha256.Sum256(originalFile)
	executable, err := os.Executable()
	if err != nil {
		t.Fatalf("locate current test executable: %v", err)
	}
	cmd := exec.Command(executable)
	cmd.Env = append(os.Environ(),
		"PVD_SQLITE_INTERRUPTED_WRITER=1",
		"PVD_SQLITE_WRITER_DB="+dbPath,
		"PVD_SQLITE_WRITER_READY="+readyPath,
		"PVD_SQLITE_WRITER_ORIGINAL_SHA256="+hex.EncodeToString(originalHash[:]),
	)
	cmd.Stdin = bytes.NewReader([]byte(hex.EncodeToString(key)))
	var childStdout, childStderr bytes.Buffer
	cmd.Stdout = &childStdout
	cmd.Stderr = &childStderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start isolated writer process: %v", err)
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	waitFinished := false
	defer func() {
		if !waitFinished {
			_ = cmd.Process.Kill()
			<-waitCh
		}
	}()

	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	ready := false
	for !ready {
		select {
		case waitErr := <-waitCh:
			waitFinished = true
			t.Fatalf("writer process exited before preparing its interrupted transaction: %v; stdout=%s stderr=%s", waitErr, childStdout.String(), childStderr.String())
		case <-ticker.C:
			_, err := os.Stat(readyPath)
			ready = err == nil
		case <-deadline.C:
			_ = cmd.Process.Kill()
			<-waitCh
			waitFinished = true
			t.Fatal("writer process did not prepare a durable uncommitted write within 15 seconds")
		}
	}

	journalPath := dbPath + "-journal"
	journal, err := os.ReadFile(journalPath)
	if err != nil || len(journal) == 0 {
		t.Fatalf("writer did not leave a nonempty rollback journal before interruption: %v", err)
	}
	if bytes.Contains(journal, []byte(sentinel)) {
		t.Fatal("synthetic plaintext sentinel appeared in the interrupted rollback journal")
	}
	interruptedFile, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("read database pages before interrupting writer: %v", err)
	}
	if bytes.Equal(interruptedFile, originalFile) {
		t.Fatal("uncommitted write did not spill modified database pages to disk; recovery path was not exercised")
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("interrupt writer process: %v; stdout=%s stderr=%s", err, childStdout.String(), childStderr.String())
	}
	waitErr := <-waitCh
	waitFinished = true
	if waitErr == nil || !strings.Contains(waitErr.Error(), "killed") {
		t.Fatalf("writer was not confirmed interrupted: %v", waitErr)
	}

	db = openDatabase(t, dbPath, key, "rw")
	var recovered string
	if err := db.QueryRow(`SELECT payload FROM records WHERE id=1`).Scan(&recovered); err != nil {
		db.Close()
		t.Fatalf("read row after SQLite hot-journal recovery: %v", err)
	}
	if recovered != originalPayload {
		db.Close()
		t.Fatal("interrupted transaction was not rolled back to the committed record")
	}
	assertIntegrity(t, db)
	if err := db.Close(); err != nil {
		t.Fatalf("close database after process-interruption recovery: %v", err)
	}
	recoveredFile, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("read recovered encrypted database: %v", err)
	}
	if !bytes.Equal(recoveredFile, originalFile) {
		t.Fatal("SQLite recovery did not restore the original encrypted database bytes")
	}
	if _, err := os.Stat(journalPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rollback journal remains after recovery: %v", err)
	}
	assertSentinelAbsent(t, artifactPaths(dbPath)...)
}

func openDatabase(t *testing.T, path string, key []byte, mode string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", dataSourceName(path, key, mode))
	if err != nil {
		t.Fatalf("open encrypted SQLite database: %v", err)
	}
	db.SetMaxOpenConns(2)
	db.SetMaxIdleConns(2)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		t.Fatalf("initialize encrypted SQLite connection: %v", err)
	}
	return db
}

func dataSourceName(path string, key []byte, mode string) string {
	absolute, err := filepath.Abs(path)
	if err != nil {
		panic("test fixture path must be absolute")
	}
	uriPath := filepath.ToSlash(absolute)
	query := url.Values{}
	query.Set("hexkey", hex.EncodeToString(key))
	query.Set("mode", mode)
	query.Set("vfs", "adiantum")
	fileURL := url.URL{Scheme: "file", RawQuery: query.Encode()}
	if runtime.GOOS == "windows" {
		fileURL.Opaque = uriPath
	} else {
		fileURL.Path = uriPath
	}
	return fileURL.String()
}

func newKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal("generate ephemeral test key")
	}
	t.Cleanup(func() {
		for i := range key {
			key[i] = 0
		}
	})
	return key
}

func assertRecordAndIntegrity(t *testing.T, db *sql.DB) {
	t.Helper()
	var got string
	if err := db.QueryRow(`SELECT payload FROM records WHERE id=1`).Scan(&got); err != nil {
		t.Fatalf("read backed-up synthetic record: %v", err)
	}
	if !strings.HasPrefix(got, sentinel) {
		t.Fatal("backup or restored database returned unexpected synthetic content")
	}
	assertIntegrity(t, db)
}

func assertIntegrity(t *testing.T, db *sql.DB) {
	t.Helper()
	var result string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&result); err != nil {
		t.Fatalf("run SQLite integrity_check: %v", err)
	}
	if result != "ok" {
		t.Fatalf("SQLite integrity_check returned %q, want ok", result)
	}
}

func assertWrongKeyReadFailsAndPreserves(t *testing.T, dbPath string, wrongKey []byte) {
	t.Helper()
	before := snapshotArtifacts(t, dbPath)
	db, err := sql.Open("sqlite3", dataSourceName(dbPath, wrongKey, "rw"))
	if err != nil {
		t.Fatalf("prepare no-create wrong-key connection: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	pingErr := db.PingContext(ctx)
	var count int
	readErr := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM records`).Scan(&count)
	closeErr := db.Close()
	if pingErr != nil {
		t.Fatalf("wrong-key connection did not reach the actual database-read phase: %v", pingErr)
	}
	if readErr == nil {
		t.Fatal("wrong key allowed an actual query to read the existing database")
	}
	if closeErr != nil {
		t.Fatalf("close wrong-key connection: %v", closeErr)
	}
	if after := snapshotArtifacts(t, dbPath); !reflect.DeepEqual(before, after) {
		t.Fatal("failed wrong-key read changed an existing database artifact")
	}
}

func artifactPaths(dbPath string) []string {
	return []string{dbPath, dbPath + "-wal", dbPath + "-journal", dbPath + "-shm"}
}

func snapshotArtifacts(t *testing.T, dbPath string) map[string][32]byte {
	t.Helper()
	snapshot := make(map[string][32]byte)
	for _, path := range artifactPaths(dbPath) {
		contents, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatalf("read database artifact %s: %v", filepath.Base(path), err)
		}
		snapshot[filepath.Base(path)] = sha256.Sum256(contents)
	}
	return snapshot
}

func assertSentinelAbsent(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		contents, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatalf("read fixture artifact %s: %v", filepath.Base(path), err)
		}
		if bytes.Contains(contents, []byte(sentinel)) {
			t.Fatalf("synthetic plaintext sentinel appeared in persistent artifact %s", filepath.Base(path))
		}
	}
}

func assertEncryptedHeader(t *testing.T, path string) {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read encrypted database header: %v", err)
	}
	if len(contents) == 0 {
		t.Fatal("encrypted database file is empty")
	}
	if bytes.HasPrefix(contents, []byte("SQLite format 3\x00")) {
		t.Fatal("database begins with the plaintext SQLite file header")
	}
}

func nonemptyFilesIn(t *testing.T, directory string) []string {
	t.Helper()
	var paths []string
	err := filepath.WalkDir(directory, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() && info.Size() > 0 {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("inspect only the private SQLite temporary fixture: %v", err)
	}
	return paths
}

func nonemptyTemporaryFiles(t *testing.T, fixtureRoot, dbPath string) []string {
	t.Helper()
	var paths []string
	for _, path := range nonemptyFilesIn(t, fixtureRoot) {
		if !isDatabaseArtifact(path, dbPath) {
			paths = append(paths, path)
		}
	}
	if runtime.GOOS != "linux" {
		return paths
	}

	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Logf("cannot inspect this process's unlinked fixture files: %v", err)
		return paths
	}
	fixturePrefix := filepath.Clean(fixtureRoot) + string(os.PathSeparator)
	for _, entry := range entries {
		fdPath := filepath.Join("/proc/self/fd", entry.Name())
		target, err := os.Readlink(fdPath)
		if err != nil || !strings.HasSuffix(target, " (deleted)") {
			continue
		}
		target = filepath.Clean(strings.TrimSuffix(target, " (deleted)"))
		if !strings.HasPrefix(target, fixturePrefix) || isDatabaseArtifact(target, dbPath) {
			continue
		}
		contents, err := os.ReadFile(fdPath)
		if err == nil && len(contents) > 0 {
			paths = append(paths, fdPath)
		}
	}
	return paths
}

func isDatabaseArtifact(path, dbPath string) bool {
	path = filepath.Clean(path)
	for _, artifact := range artifactPaths(dbPath) {
		if path == filepath.Clean(artifact) {
			return true
		}
	}
	return false
}
