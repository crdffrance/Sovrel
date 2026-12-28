// Package model defines the version-one manifest and job configuration.
package model

import (
	"context"
	"io"
	"os"
	"time"
)

type Root struct {
	// CheckSource binds a delegated directory to its locally approved filesystem.
	CheckSource func(string, os.FileInfo) bool `yaml:"-" json:"-"`
	Name        string                         `yaml:"name"`
	Path        string                         `yaml:"path"`
	// OriginalPath is the logical source path when Path points to a read-only OS snapshot.
	OriginalPath string   `yaml:"-"`
	Include      []string `yaml:"include"`
	Exclude      []string `yaml:"exclude"`
	Marker       string   `yaml:"marker"`
	Cautious     bool     `yaml:"cautious"`
}

const (
	SQLTransaction        = "transaction"
	SQLLocked             = "locked"
	SQLBestEffort         = "best-effort"
	DefaultSQLLockTimeout = 5 * time.Minute
)

type Database struct {
	PITRBase     string        `yaml:"pitr_base,omitempty"`
	BinlogDir    string        `yaml:"binlog_dir,omitempty"`
	Table        string        `yaml:"table,omitempty"`
	PGUser       string        `yaml:"pg_user,omitempty"`
	PGHost       string        `yaml:"pg_host,omitempty"`
	Engine       string        `yaml:"engine"`
	Name         string        `yaml:"name"`
	DefaultsFile string        `yaml:"defaults_file"`
	Consistency  string        `yaml:"consistency,omitempty"`
	LockTimeout  time.Duration `yaml:"lock_timeout,omitempty"`
}
type Capture struct {
	Kind   string `yaml:"kind"`
	Source string `yaml:"source,omitempty"`
}
type Job struct {
	Capture       *Capture  `yaml:"capture,omitempty"`
	Name          string    `yaml:"name"`
	Roots         []Root    `yaml:"roots"`
	Database      *Database `yaml:"database"`
	RetentionDays int       `yaml:"retention_days"`
	// Path and its options form the concise, one-directory file backup syntax.
	// Roots remains available for configurations written before v0.1.12.
	Path        string   `yaml:"path"`
	Alias       string   `yaml:"alias"`
	Include     []string `yaml:"include"`
	Exclude     []string `yaml:"exclude"`
	Marker      string   `yaml:"marker"`
	Cautious    bool     `yaml:"cautious"`
	KeepForever bool     `yaml:"keep_forever"`
}

// ArchiveFile is an exact, mandatory member of a database recovery set.
// A cache hit is valid only for the same validation scope and file stamp.
type ArchiveFile struct {
	Path, Name, Scope string
	Size              int64
	ModTime           time.Time
	Validate          func(context.Context, io.ReaderAt) error
	// Optional single-pass equivalent for sequential archive members.
	ValidateStream func(context.Context, io.Reader) error
}
type Options struct {
	InventorySchedule       []byte
	Archive                 []ArchiveFile
	ArchiveIndex            []byte
	SQLChunks               *[]int
	SQLExportLock, SQLCache string
	ExtendedMetadata        bool
	StreamManifest          bool // publish bounded pages and return just the header for large jobs
	Host                    string
	CacheDir                string
	ExcludePaths            []string
	Compression             string
	SourceSnapshots         string // legacy auto, required, or off setting
	StrictLockedFiles       bool
	Info                    func(string)
	Warning                 func(string)
	Workers                 int                   // concurrent repository operations; zero uses the default
	CacheCleanupProgress    func(done, total int) // committed local pack removals, separate from downloads
	CacheProgress           func(done, total int) // authenticated index count, not source bytes
	Progress                func(Stats)
	BatchProgress           bool // Coalesce per-file notifications for sampled CLI observers.
	PaceSource              func(context.Context, int) error
	BackgroundEstimate      bool        // an optional parallel count may yield to the real backup
	SourceScanned           func(Stats) // complete file walk, before draining uploads
	BeforeCommit            func()
	Timings                 func(map[string]time.Duration) // Optional diagnostics, spans can overlap.
	Debug                   func(string)
	Dump                    func(context.Context, Job, func(io.Reader, time.Time) error) error
}
type Stats struct {
	DiscardedBytes int64 `json:"discarded_source_bytes,omitempty"` // Classified source bytes from rejected reads, including retries.
	WithheldBytes  int64 `json:"withheld_source_bytes,omitempty"`  // Unique raw bytes removed before pack submission.

	// Logical bounds of a large regular file being read. Live progress only.
	MemoryPressure, IOPressure          bool   `json:"-"`
	FileStart, FileSize                 int64  `json:"-"`
	CacheHitFiles                       int64  `json:"cache_hit_files,omitempty"`
	SourceReadFiles                     int64  `json:"source_read_files,omitempty"`
	DiskBusyPercent                     int64  `json:"disk_busy_percent,omitempty"`
	TransientOmissions, DeniedOmissions int64  `json:"-"`
	Files                               int64  `json:"files"`
	SkippedLockedFiles                  int64  `json:"skipped_locked_files,omitempty"`
	SkippedSourceEntries                int64  `json:"skipped_source_entries,omitempty"`
	PendingPackBytes, PendingChunks     int64  `json:"-"`
	SQLExportedBytes                    int64  `json:"-"`
	ProcessedBytes                      int64  `json:"-"` // bytes visited, including files reused without reading
	CurrentPath                         string `json:"-"`
	ReadBytes                           int64  `json:"read_bytes"`
	ReusedBytes                         int64  `json:"reused_bytes"`
	NewBytes                            int64  `json:"new_bytes"`
	SavedBytes                          int64  `json:"compression_saved_bytes"`
	UploadedBytes                       int64  `json:"uploaded_content_bytes"`
	MetadataBytes                       int64  `json:"uploaded_metadata_bytes"`
	VerifiedBytes                       int64  `json:"downloaded_verification_bytes"`

	PackWait   time.Duration `json:"-"` // elapsed waiting for a worker, live samples only
	UploadTime time.Duration `json:"-"`
}

// SQLQueuedBytes is expressed in source bytes. Never subtract compressed
// transfer bytes from the amount exported. A pack remains pending through
// remote verification and index registration.
func (s Stats) SQLQueuedBytes() int64 {
	return max(0, s.SQLExportedBytes-s.ProcessedBytes) + s.PendingPackBytes
}

type Snapshot struct {
	ChangeAlert          string    `json:"change_alert,omitempty"`
	Pages                []string  `json:"pages,omitempty"`
	Packs                []string  `json:"pack_hints,omitempty"`
	Version              int       `json:"version"`
	ID                   string    `json:"id,omitempty"`
	Host                 string    `json:"host"`
	Job                  string    `json:"job"`
	Created              time.Time `json:"created"`
	SourceConsistency    string    `json:"source_consistency,omitempty"`
	SkippedLockedFiles   int64     `json:"skipped_locked_files,omitempty"`
	SkippedLockedPaths   []string  `json:"skipped_locked_paths,omitempty"`
	SkippedSourceEntries int64     `json:"skipped_source_entries,omitempty"`
	SkippedSourcePaths   []string  `json:"skipped_source_paths,omitempty"`
	Entries              []Entry   `json:"entries"`
}

func (s Snapshot) OmittedEntries() int64 { return s.SkippedLockedFiles + s.SkippedSourceEntries }

type Entry struct {
	Attributes map[string][]byte `json:"attributes,omitempty"`
	PackRefs   []uint32          `json:"pack_refs,omitempty"`
	Path       string            `json:"path"`
	Kind       string            `json:"kind"` // dir, file, symlink, hardlink
	Mode       uint32            `json:"mode"` // os.FileMode
	UID        int               `json:"uid"`
	GID        int               `json:"gid"`
	Mtime      time.Time         `json:"mtime"`
	Size       int64             `json:"size,omitempty"`
	Target     string            `json:"target,omitempty"` // link target, or canonical archive path for a hard link
	Chunks     []string          `json:"chunks,omitempty"`
}
