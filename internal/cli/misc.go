// internal/cli/misc.go
package cli

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aprudkin/sshai/internal/artifact"
	"github.com/aprudkin/sshai/internal/config"
	"github.com/aprudkin/sshai/internal/runlog"
	"github.com/aprudkin/sshai/internal/session"
	"github.com/kevinburke/ssh_config"
)

// ---- log ----

// logCommandClipRunes is the brief's exact clip width for a log line's
// command field (its own example line ends "journalctl -u postgres…").
const logCommandClipRunes = 60

// Log implements `sshai log [--host H] [--since T] [--grep P] [--limit N]`:
// it searches the run-log index (runlog.Search) and prints one line per
// matching run, newest-first, in the brief's exact shape.
func Log(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("log", flag.ContinueOnError)
	fs.SetOutput(stderr)
	host := fs.String("host", "", "filter by host")
	grep := fs.String("grep", "", "filter: substring match on command text")
	since := fs.String("since", "", `only runs at or after this time: a duration ("2h", "30m", "7d") or a date ("2026-08-01")`)
	limit := fs.Int("limit", 20, "maximum number of runs to print")

	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "log: usage: sshai log [--host H] [--since T] [--grep P] [--limit N]")
		return exitUsage
	}

	var sinceTime time.Time
	if *since != "" {
		t, err := parseSince(*since, time.Now())
		if err != nil {
			fmt.Fprintf(stderr, "log: %v\n", err)
			return exitUsage
		}
		sinceTime = t
	}

	store, err := openQueryStore()
	if err != nil {
		fmt.Fprintf(stderr, "log: %v\n", err)
		return exitUsage
	}
	defer store.Close()

	runs, err := runlog.Search(store.DB, *host, *grep, sinceTime, *limit)
	if err != nil {
		fmt.Fprintf(stderr, "log: %v\n", err)
		return exitUsage
	}

	for _, m := range runs {
		fmt.Fprintln(stdout, formatLogLine(m))
	}
	return 0
}

// formatLogLine renders one run the way `sshai log` prints it — the
// brief's exact shape: "<id>  <ts>  <host>
// exit=<n>|transport-error=<x>|local-error=<x> <duration> <command>",
// with the command clipped to
// logCommandClipRunes runes. Body-file runs store Meta.Command as
// "body:<hash> <preview>" (Task 11's contract, already redacted by
// runlog.Preview at write time) — the clip here applies to whatever the
// column holds, no special-casing needed.
func formatLogLine(m artifact.Meta) string {
	status := fmt.Sprintf("exit=%d", m.Exit)
	if m.TransportErr != "" {
		status = "transport-error=" + m.TransportErr
	}
	if m.SetupErr != "" {
		status = "setup-error=" + m.SetupErr
	}
	if m.LocalError != "" {
		status = "local-error=" + m.LocalError
	}
	if m.ShellStateMode != "" {
		status += " shell-state=" + m.ShellStateMode
	}
	return fmt.Sprintf("%s  %s  %s  %s  %s  %s",
		m.ID, m.Ts.UTC().Format(time.RFC3339), m.Host, status,
		artifact.HumanDuration(m.DurationMs), clipRunes(m.Command, logCommandClipRunes))
}

// clipRunes returns s unchanged when it holds at most n runes, else the
// first n runes followed by a single "…" marker.
func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// parseSince parses --since's value relative to now: a manually-handled
// "<N>d" day suffix first (time.ParseDuration has no day unit), else
// anything time.ParseDuration itself accepts ("2h", "30m"), else an
// absolute date ("2006-01-02").
func parseSince(s string, now time.Time) (time.Time, error) {
	if d, ok := parseDaySuffix(s); ok {
		return now.Add(-d), nil
	}
	if d, err := time.ParseDuration(s); err == nil {
		return now.Add(-d), nil
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf(`invalid --since %q: want a duration ("2h", "30m", "7d") or a date ("2026-08-01")`, s)
}

// parseDaySuffix recognizes "<N>d" (e.g. "7d"), the one duration unit
// time.ParseDuration does not support natively.
func parseDaySuffix(s string) (time.Duration, bool) {
	if len(s) < 2 || s[len(s)-1] != 'd' {
		return 0, false
	}
	n, err := strconv.Atoi(s[:len(s)-1])
	if err != nil || n < 0 {
		return 0, false
	}
	return time.Duration(n) * 24 * time.Hour, true
}

// ---- hosts ----

// Hosts implements `sshai hosts`: the union of every non-wildcard Host
// pattern in $HOME/.ssh/config and every key in config.Hosts, one line
// each, sorted by name for deterministic output.
func Hosts(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("hosts", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "hosts: usage: sshai hosts")
		return exitUsage
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(stderr, "hosts: load config: %v\n", err)
		return exitUsage
	}

	sshHosts, err := sshConfigHosts()
	if err != nil {
		fmt.Fprintf(stderr, "hosts: %v\n", err)
		return exitUsage
	}

	seen := make(map[string]bool, len(sshHosts)+len(cfg.Hosts))
	for _, h := range sshHosts {
		seen[h] = true
	}
	for h := range cfg.Hosts {
		seen[h] = true
	}
	names := make([]string, 0, len(seen))
	for h := range seen {
		names = append(names, h)
	}
	sort.Strings(names)

	for _, h := range names {
		fmt.Fprintf(stdout, "%s  os=%s  readonly=%t\n", h, hostOS(cfg, h), cfg.Hosts[h].Readonly)
	}
	return 0
}

// hostOS resolves a host's displayed OS per the brief's fallback order:
// cached session facts first (ground truth from an actual probe), else
// config.toml's [hosts.X] os, else "-" when neither is known. A LoadFacts
// error (e.g. a corrupt facts.json) is treated the same as "no facts" —
// hosts is a best-effort inventory listing, not a place to abort on a
// single host's cache corruption.
func hostOS(cfg config.Config, host string) string {
	if facts, ok, err := session.LoadFacts(cfg.Root, host); err == nil && ok && facts.OS != "" {
		return facts.OS
	}
	if hc, ok := cfg.Hosts[host]; ok && hc.OS != "" {
		return hc.OS
	}
	return "-"
}

// sshConfigHosts parses $HOME/.ssh/config via ssh_config.Decode on an
// explicitly opened file — never ssh_config.Get/UserSettings' own
// config-file lookup, which resolves $HOME internally via its own
// unexported homedir() and so can't be redirected from a test. Returns
// every non-wildcard Host pattern across every Host block, including the
// file's own implicit leading "Host *" (itself a "*" pattern, so it is
// filtered by the very same rule as any real wildcard entry like "Host
// *.internal" — no special-casing needed). A missing ~/.ssh/config is not
// an error: it just means no ssh_config-based hosts to report.
func sshConfigHosts() ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolve home dir: %w", err)
	}
	path := filepath.Join(home, ".ssh", "config")
	f, err := os.Open(path) // #nosec G304 -- path is the fixed .ssh/config child of the OS-reported home directory.
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()

	parsed, err := ssh_config.Decode(f)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}

	var hosts []string
	for _, h := range parsed.Hosts {
		for _, p := range h.Patterns {
			s := p.String()
			if strings.ContainsAny(s, "*?") {
				continue
			}
			hosts = append(hosts, s)
		}
	}
	return hosts, nil
}

// ---- gc ----

const (
	tmpOrphanAge = 10 * time.Minute

	// Readers already treat every nonzero pruned value as unavailable. Commit
	// this retry marker before unlinking, so failures or crashes cannot leave
	// missing data on a row still advertised as live. Finalized rows use 1.
	pendingPrune = 2
)

// Gc implements `sshai gc [--dry-run]`.
func Gc(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("gc", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dryRun := fs.Bool("dry-run", false, "report candidates without deleting or marking them")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "gc: usage: sshai gc [--dry-run]")
		return exitUsage
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(stderr, "gc: load config: %v\n", err)
		return exitUsage
	}
	var store *artifact.Store
	if *dryRun {
		store, err = openGCPreview(cfg.Root)
	} else {
		store, err = artifact.OpenStore(cfg.Root)
	}
	if err != nil {
		fmt.Fprintf(stderr, "gc: open store: %v\n", err)
		return exitUsage
	}
	if store.DB != nil {
		defer store.Close()
	}

	pruned, freed, err := gcStore(store, retentionCutoff(cfg.RetentionDays, time.Now()), cfg.RetentionMaxBytes, nil,
		gcOptions{dryRun: *dryRun, cleanTmp: true})
	if err != nil {
		fmt.Fprintf(stderr, "gc: %v\n", err)
		return exitUsage
	}
	if *dryRun {
		fmt.Fprintf(stdout, "would prune %d artifacts, free %s\n", pruned, artifact.HumanBytes(freed))
	} else {
		fmt.Fprintf(stdout, "pruned %d artifacts, freed %s\n", pruned, artifact.HumanBytes(freed))
	}
	return 0
}

// Preview must not initialize a missing index or migrate an existing one.
func openGCPreview(root string) (*artifact.Store, error) {
	store := &artifact.Store{Root: root}
	info, err := os.Lstat(root)
	if os.IsNotExist(err) {
		return store, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("refuse non-directory store root %s", root)
	}
	dbPath, err := filepath.Abs(filepath.Join(root, "db.sqlite"))
	if err != nil {
		return nil, err
	}
	info, err = os.Lstat(dbPath)
	if os.IsNotExist(err) {
		return store, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("refuse non-regular database %s", dbPath)
	}
	dbPath = filepath.ToSlash(dbPath)
	if !strings.HasPrefix(dbPath, "/") {
		dbPath = "/" + dbPath
	}
	dsn := url.URL{Scheme: "file", Path: dbPath, RawQuery: "mode=ro&_pragma=busy_timeout(5000)"}
	store.DB, err = sql.Open("sqlite", dsn.String())
	return store, err
}

func retentionCutoff(retentionDays int, now time.Time) time.Time {
	return now.AddDate(0, 0, -retentionDays)
}

// maybeGC is non-fatal and runs after all artifact saves for an invocation.
// A cheap index query handles the normal case, including age below the size
// cap. The automatic path never scans the artifact directory for temp files.
func maybeGC(store *artifact.Store, cfg config.Config, stderr io.Writer, protect map[string]bool) {
	cutoff := retentionCutoff(cfg.RetentionDays, time.Now())
	var total int64
	var oldest sql.NullString
	var status int
	err := store.DB.QueryRow(`SELECT COALESCE(SUM(bytes) FILTER (WHERE pruned=0),0),
		MIN(ts) FILTER (WHERE pruned=0), COALESCE(MAX(pruned),0)
		FROM runs WHERE pruned IN (0,?)`, pendingPrune).Scan(&total, &oldest, &status)
	if err != nil {
		fmt.Fprintf(stderr, "run: gc eligibility check: %v\n", err)
		return
	}
	if status != pendingPrune && (cfg.RetentionMaxBytes <= 0 || total <= cfg.RetentionMaxBytes) {
		if !oldest.Valid {
			return
		}
		ts, err := time.Parse(time.RFC3339, oldest.String)
		if err != nil {
			fmt.Fprintf(stderr, "run: gc eligibility check: %v\n", err)
			return
		}
		if !ts.Before(cutoff) {
			return
		}
	}
	if _, _, err := gcStore(store, cutoff, cfg.RetentionMaxBytes, protect, gcOptions{}); err != nil {
		fmt.Fprintf(stderr, "run: opportunistic gc: %v\n", err)
	}
}

type gcOptions struct {
	dryRun   bool
	cleanTmp bool
}

type gcCandidate struct {
	id      string
	bytes   int64
	old     bool
	pending bool
}

// gcPlan subtracts expired artifacts first, then fits the remaining artifacts
// under the cap, oldest first. Protected IDs count toward the cap but are
// never selected. Store timestamps are canonical UTC RFC3339, so SQL's order
// is chronological, with rowid breaking ties.
func gcPlan(ctx context.Context, conn *sql.Conn, cutoff time.Time, maxBytes int64, protect map[string]bool) ([]gcCandidate, error) {
	rows, err := conn.QueryContext(ctx, `SELECT id, art_id, ts, bytes, pruned<>0
		FROM runs WHERE pruned IN (0,?) ORDER BY ts, id`, pendingPrune)
	if err != nil {
		return nil, fmt.Errorf("query runs: %w", err)
	}
	defer rows.Close()
	var all []gcCandidate
	var remaining int64
	for rows.Next() {
		var c gcCandidate
		var rowID int64
		var ts string
		if err := rows.Scan(&rowID, &c.id, &ts, &c.bytes, &c.pending); err != nil {
			return nil, fmt.Errorf("scan run: %w", err)
		}
		if rowID <= 0 || c.id != "a"+strconv.FormatInt(rowID, 10) || c.bytes < 0 {
			return nil, fmt.Errorf("invalid artifact metadata for run %d", rowID)
		}
		if !c.pending {
			if !cutoff.IsZero() {
				t, err := time.Parse(time.RFC3339, ts)
				if err != nil {
					return nil, fmt.Errorf("parse timestamp for %s: %w", c.id, err)
				}
				c.old = t.Before(cutoff)
			}
			if !c.old || protect[c.id] {
				remaining += c.bytes
			}
		}
		all = append(all, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query runs: %w", err)
	}

	plan := all[:0]
	for _, c := range all {
		if protect[c.id] {
			continue
		}
		if c.old || c.pending {
			plan = append(plan, c)
		} else if maxBytes > 0 && remaining > maxBytes {
			plan = append(plan, c)
			remaining -= c.bytes
		}
	}
	return plan, nil
}

// gcStore retains the run rows and never touches history, audit or shell state.
// A write transaction serializes planning with other collectors. Its durable
// markers are committed before a second transaction unlinks and finalizes;
// interrupted finalization is idempotent on the next pass.
func gcStore(store *artifact.Store, cutoff time.Time, maxBytes int64, protect map[string]bool, opts gcOptions) (pruned int, freed int64, err error) {
	ctx := context.Background()
	var conn *sql.Conn
	if store.DB != nil {
		conn, err = store.DB.Conn(ctx)
		if err != nil {
			return 0, 0, err
		}
		defer conn.Close()
	}
	var plan []gcCandidate
	var art *os.Root
	defer func() {
		if art != nil {
			_ = art.Close()
		}
	}()
	prepare := func() error {
		if conn != nil {
			plan, err = gcPlan(ctx, conn, cutoff, maxBytes, protect)
			if err != nil {
				return err
			}
		}
		if len(plan) == 0 && !opts.cleanTmp {
			return nil
		}
		art, err = openGCArtifacts(store.Root)
		if err != nil {
			return err
		}
		for _, c := range plan {
			size, err := gcArtifact(art, c.id, false)
			if err != nil {
				return err
			}
			if opts.dryRun {
				pruned++
				freed += size
			} else if !c.pending {
				if _, err := conn.ExecContext(ctx, `UPDATE runs SET pruned=? WHERE art_id=?`, pendingPrune, c.id); err != nil {
					return fmt.Errorf("mark %s pending prune: %w", c.id, err)
				}
			}
		}
		return nil
	}
	cleanTmp := func() error {
		if !opts.cleanTmp || art == nil {
			return nil
		}
		n, err := gcOrphans(art, time.Now().Add(-tmpOrphanAge), opts.dryRun)
		freed += n
		return err
	}
	if opts.dryRun {
		if err := prepare(); err != nil {
			return pruned, freed, err
		}
		err = cleanTmp()
		return pruned, freed, err
	}
	if err := gcWrite(ctx, conn, prepare); err != nil {
		return 0, 0, err
	}
	if len(plan) == 0 && art == nil {
		return 0, 0, nil
	}
	err = gcWrite(ctx, conn, func() error {
		for _, c := range plan {
			res, err := conn.ExecContext(ctx, `UPDATE runs SET pruned=1 WHERE art_id=? AND pruned=?`, c.id, pendingPrune)
			if err != nil {
				return fmt.Errorf("finish pruning %s: %w", c.id, err)
			}
			affected, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if affected == 0 {
				continue // a concurrent collector finished this candidate
			}
			size, err := gcArtifact(art, c.id, true)
			if err != nil {
				return err
			}
			pruned++
			freed += size
		}
		return cleanTmp()
	})
	return pruned, freed, err
}

func gcWrite(ctx context.Context, conn *sql.Conn, fn func() error) error {
	// Store.Save takes SQLite's writer lock before creating its temporary
	// file. Hold the same lock while looking for and deleting orphans, even
	// if a live writer could have been stalled longer than tmpOrphanAge.
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return fmt.Errorf("reserve store writer: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			if _, err := conn.ExecContext(ctx, `ROLLBACK`); err != nil {
				_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			}
		}
	}()
	if err := fn(); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return fmt.Errorf("commit gc: %w", err)
	}
	committed = true
	return nil
}

func openGCArtifacts(root string) (*os.Root, error) {
	path := filepath.Join(root, "art")
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("refuse non-directory artifact path %s", path)
	}
	art, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	opened, err := art.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		_ = art.Close()
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("artifact directory changed while opening %s", path)
	}
	return art, nil
}

func gcArtifact(art *os.Root, name string, remove bool) (int64, error) {
	if art == nil {
		return 0, nil
	}
	info, err := art.Lstat(name)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("inspect artifact %s: %w", name, err)
	}
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("refuse non-regular artifact %s", name)
	}
	if remove {
		return unlinkGCFile(art, name, info.Size())
	}
	return info.Size(), nil
}

// Only the artifact store's current and legacy temporary names are eligible.
func gcTempName(name string) bool {
	base, ok := strings.CutSuffix(name, ".tmp")
	if !ok {
		return false
	}
	if suffix, ok := strings.CutPrefix(base, ".artifact-"); ok {
		return suffix != ""
	}
	id, ok := strings.CutPrefix(base, "a")
	if !ok || id == "" {
		return false
	}
	for i := range len(id) {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
	}
	return true
}

func gcOrphans(art *os.Root, cutoff time.Time, dryRun bool) (freed int64, err error) {
	dir, err := art.Open(".")
	if err != nil {
		return 0, err
	}
	defer dir.Close()
	for {
		entries, readErr := dir.ReadDir(128)
		for _, e := range entries {
			name := e.Name()
			if !e.Type().IsRegular() || !gcTempName(name) {
				continue
			}
			info, err := art.Lstat(name)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return freed, err
			}
			if !info.Mode().IsRegular() || info.ModTime().After(cutoff) {
				continue
			}
			size := info.Size()
			if !dryRun {
				size, err = unlinkGCFile(art, name, size)
				if err != nil {
					return freed, err
				}
			}
			freed += size
		}
		if readErr == io.EOF {
			return freed, nil
		}
		if readErr != nil {
			return freed, readErr
		}
	}
}

func unlinkGCFile(art *os.Root, name string, size int64) (int64, error) {
	if err := art.Remove(name); err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("remove %s: %w", name, err)
	}
	return size, nil
}
