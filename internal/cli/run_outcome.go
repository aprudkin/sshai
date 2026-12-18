package cli

import "github.com/aprudkin/sshai/internal/artifact"

type runOutcomeKind uint8

const (
	runOutcomeInvalid runOutcomeKind = iota
	runOutcomeSuccess
	runOutcomeRemoteNonZero
	runOutcomeLocalFailure
	runOutcomeTransportFailure
	runOutcomeSetupFailure
	runOutcomePolicyDenied
	runOutcomeInternalFailure
)

// RunOutcome is the result of running one host. Saved outcomes always carry
// artifact metadata; policy and internal failures never do. Callers classify
// the result by Kind instead of interpreting a nil Meta together with an exit
// code.
type RunOutcome struct {
	kind         runOutcomeKind
	meta         artifact.Meta
	hasMeta      bool
	internalExit int
}

func newSavedRunOutcome(meta artifact.Meta) RunOutcome {
	kind := runOutcomeSuccess
	switch {
	case meta.LocalError != "":
		kind = runOutcomeLocalFailure
	case meta.SetupErr != "":
		kind = runOutcomeSetupFailure
	case meta.TransportErr != "":
		kind = runOutcomeTransportFailure
	case meta.Exit != 0:
		kind = runOutcomeRemoteNonZero
	}
	return RunOutcome{kind: kind, meta: meta, hasMeta: true}
}

func newPolicyDeniedOutcome() RunOutcome {
	return RunOutcome{kind: runOutcomePolicyDenied}
}

func newInternalFailureOutcome(exitCode int) RunOutcome {
	return RunOutcome{kind: runOutcomeInternalFailure, internalExit: exitCode}
}

func (o RunOutcome) Kind() runOutcomeKind { return o.kind }

func (o RunOutcome) Meta() (artifact.Meta, bool) { return o.meta, o.hasMeta }

func (o RunOutcome) ArtifactID() string {
	if !o.hasMeta {
		return ""
	}
	return o.meta.ID
}

func (o RunOutcome) ExitCode() int {
	switch o.kind {
	case runOutcomeSuccess:
		return 0
	case runOutcomeRemoteNonZero:
		return o.meta.Exit
	case runOutcomeLocalFailure:
		return exitUsage
	case runOutcomeTransportFailure:
		return exitTransport
	case runOutcomeSetupFailure:
		return exitSetup
	case runOutcomePolicyDenied:
		return exitPolicy
	case runOutcomeInternalFailure:
		return o.internalExit
	default:
		return exitUsage
	}
}

func (k runOutcomeKind) name() string {
	switch k {
	case runOutcomeSuccess:
		return "success"
	case runOutcomeRemoteNonZero:
		return "remote_nonzero"
	case runOutcomeLocalFailure:
		return "local_failure"
	case runOutcomeTransportFailure:
		return "transport_failure"
	case runOutcomeSetupFailure:
		return "setup_failure"
	case runOutcomePolicyDenied:
		return "policy_denied"
	case runOutcomeInternalFailure:
		return "internal_failure"
	default:
		return "invalid"
	}
}

func makeResultEntryV2(root, host string, o RunOutcome) artifact.ResultEntryV2 {
	kind := o.Kind()
	entry := artifact.ResultEntryV2{Host: host, Status: kind.name()}
	if kind == runOutcomeInvalid {
		entry.Status = runOutcomeInternalFailure.name()
	}
	if meta, ok := o.Meta(); ok {
		saved := artifact.ResultEntryForMeta(root, meta)
		entry.ResultEntry = &saved
		entry.Interpreter = meta.Interpreter
		entry.RemoteCompletion = saved.RemoteCompletion
		switch kind {
		case runOutcomeSuccess:
			entry.Command = saved.Command
			entry.Exit = &saved.Exit
		case runOutcomeRemoteNonZero:
			entry.Exit = &saved.Exit
		default:
			if entry.RemoteCompletion == "" {
				entry.RemoteCompletion = "unknown"
			}
		}
	} else if kind == runOutcomePolicyDenied {
		entry.RemoteCompletion = "not_started"
	} else {
		// Missing evidence is not proof that the body was never dispatched.
		entry.RemoteCompletion = "unknown"
	}
	return entry
}
