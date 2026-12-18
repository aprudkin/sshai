package artifact

import (
	"encoding/json"
	"path/filepath"
	"time"
)

// Summary is the top-level aggregate of a run invocation's machine-readable
// envelope. Counts are computed by the CLI result-mode layer; RenderResult
// only serializes them. The json tags are the frozen v1 field names.
type Summary struct {
	Hosts           int `json:"hosts"`
	OK              int `json:"ok"`
	Failed          int `json:"failed"`
	TransportErrors int `json:"transport_errors"`
	SetupErrors     int `json:"setup_errors,omitempty"`
	PolicyDenied    int `json:"policy_denied"`
	LocalErrors     int `json:"local_errors,omitempty"`
	WorstExit       int `json:"worst_exit"`
}

// runEntry is one host's result inside the envelope's runs[] array. Existing
// field names are the frozen v1 contract. Empty strings remain present except
// for transport_diagnostic, an additive error-only field omitted when no safe
// diagnostic is available so default envelopes remain byte-compatible.
// ResultEntry is the stable v1 per-run result schema.
type ResultEntry struct {
	ID                         string `json:"id"`
	Host                       string `json:"host"`
	Ctx                        string `json:"ctx"`
	Command                    string `json:"command"`
	Exit                       int    `json:"exit"`
	TransportError             string `json:"transport_error"`
	TransportDiagnostic        string `json:"transport_diagnostic,omitempty"`
	SetupError                 string `json:"setup_error,omitempty"`
	SetupDiagnostic            string `json:"setup_diagnostic,omitempty"`
	LocalError                 string `json:"local_error,omitempty"`
	FailurePhase               string `json:"failure_phase,omitempty"`
	RemoteCompletion           string `json:"remote_completion,omitempty"`
	ShellStateMode             string `json:"shell_state_mode,omitempty"`
	AcceptedHostKeyAlgorithm   string `json:"accepted_host_key_algorithm,omitempty"`
	AcceptedHostKeyFingerprint string `json:"accepted_host_key_fingerprint,omitempty"`
	ArtifactPath               string `json:"artifact_path"`
	Bytes                      int64  `json:"bytes"`
	Lines                      int64  `json:"lines"`
	SHA256                     string `json:"sha256"`
	DurationMs                 int64  `json:"duration_ms"`
	Ts                         string `json:"ts"`
	Truncated                  bool   `json:"truncated"`
	Binary                     bool   `json:"binary"`
	DeltaBase                  string `json:"delta_base"`
}

type envelope struct {
	SchemaVersion string        `json:"schema_version"`
	BatchID       string        `json:"batch_id"`
	Summary       Summary       `json:"summary"`
	Runs          []ResultEntry `json:"runs"`
}

// ResultEntryForMeta maps artifact metadata to the canonical v1 run schema.
func ResultEntryForMeta(root string, m Meta) ResultEntry {
	phase, completion := failureEvidence(m)
	return ResultEntry{ID: m.ID, Host: m.Host, Ctx: m.Ctx, Command: m.Command, Exit: m.Exit, TransportError: m.TransportErr, TransportDiagnostic: m.TransportDiagnostic, SetupError: m.SetupErr, SetupDiagnostic: m.SetupDiagnostic, LocalError: m.LocalError, FailurePhase: phase, RemoteCompletion: completion, ShellStateMode: m.ShellStateMode, AcceptedHostKeyAlgorithm: m.AcceptedHostKeyAlgorithm, AcceptedHostKeyFingerprint: m.AcceptedHostKeyFingerprint, ArtifactPath: filepath.Join(root, "art", m.ID), Bytes: m.Bytes, Lines: m.Lines, SHA256: m.SHA256, DurationMs: m.DurationMs, Ts: m.Ts.UTC().Format(time.RFC3339Nano), Truncated: m.Truncated, Binary: m.Binary, DeltaBase: m.DeltaBase}
}

// RenderResult builds the v1 machine-readable envelope as a single JSON
// object (no trailing newline). artifact_path is derived from root + each
// Meta.ID (the "<root>/art/<id>" convention). Marshalling cannot fail: every
// field is a JSON-serializable scalar, so the error is swallowed defensively
// rather than returned.
func RenderResult(root string, metas []Meta, summary Summary, batchID string) []byte {
	runs := make([]ResultEntry, 0, len(metas))
	for _, m := range metas {
		runs = append(runs, ResultEntryForMeta(root, m))
	}
	env := envelope{
		SchemaVersion: "v1",
		BatchID:       batchID,
		Summary:       summary,
		Runs:          runs,
	}
	b, err := json.Marshal(env)
	if err != nil {
		// Unreachable: all fields are scalars. Never emit a partial doc.
		return []byte(`{"schema_version":"v1","batch_id":"","summary":{},"runs":[]}`)
	}
	return b
}

// SummaryV2 adds a count of unsaved internal failures, a subset of Failed.
type SummaryV2 struct {
	Summary
	InternalErrors int `json:"internal_errors,omitempty"`
}

// ResultEntryV2 carries an outcome for one target. A nil ResultEntry omits
// all artifact fields; a nil Exit means no command exit code is known.
type ResultEntryV2 struct {
	*ResultEntry
	Host             string `json:"host"`
	Status           string `json:"status"`
	Interpreter      string `json:"interpreter"`
	Exit             *int   `json:"exit"`
	Command          string `json:"command,omitempty"`
	RemoteCompletion string `json:"remote_completion,omitempty"`
}

// RenderResultV2 serializes the outcomes in target order, without a newline.
func RenderResultV2(runs []ResultEntryV2, summary SummaryV2, batchID string) []byte {
	env := struct {
		SchemaVersion string          `json:"schema_version"`
		BatchID       string          `json:"batch_id"`
		Summary       SummaryV2       `json:"summary"`
		Runs          []ResultEntryV2 `json:"runs"`
	}{"v2", batchID, summary, runs}
	b, _ := json.Marshal(env)
	return b
}
