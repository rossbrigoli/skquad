package apply

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// DefaultApplyTimeout bounds a full playbook run.
const DefaultApplyTimeout = 15 * time.Minute

// Apply runs the full §6.7 pipeline: verify approval → lint → run with
// recording. Every refusal is terminal (nothing partially applied); every
// outcome carries lint findings for audit.
func (e *Engine) Apply(ctx context.Context, req Request) (*Result, error) {
	res := &Result{Status: StatusRunning, StartedAt: time.Now()}

	if len(req.Hosts) == 0 {
		return res.refuse(RefusalEmptyHosts)
	}
	if req.GitURL == "" || req.DefaultBranch == "" {
		return nil, errors.New("apply: GitURL and DefaultBranch are required")
	}
	if req.Timeout <= 0 {
		req.Timeout = DefaultApplyTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, req.Timeout)
	defer cancel()

	workDir, err := os.MkdirTemp(e.WorkRoot, "skquad-apply-")
	if err != nil {
		return nil, fmt.Errorf("apply: workdir: %w", err)
	}
	defer func() {
		// Wipe clone + certs + inventory. Recording lives in object
		// storage, not here.
		_ = os.RemoveAll(workDir)
	}()

	// 1. Approval binding: merged revision.
	fullRev, refusal, err := gitVerify(ctx, e.GitBin, req.GitURL, req.GitRev, req.DefaultBranch, workDir, req.RequireTip)
	if err != nil {
		return nil, fmt.Errorf("apply: git verify: %w", err)
	}
	if refusal != "" {
		return res.refuse(refusal)
	}
	res.RecordingID = req.ApplyID

	// 2-3. Playbook path safety and the lint gate.
	playbookPath, refusal, err := vetPlaybook(workDir, req, res)
	if err != nil || refusal != "" {
		return res.refuseOr(refusal, err)
	}

	// 4. Recorder (failure to create is not fatal — recording is
	//    best-effort by design, same as TG-10).
	rec := e.startRecorder(req, fullRev)

	// 5. SSH material: per-host CA certs (or one static key).
	knownHostsFile, hostArgs, refused, err := writeSSHMaterial(ctx, req, workDir)
	if err != nil || refused {
		return res.refuseOr(RefusalCertMint, err)
	}

	// 6. Run ansible.
	inventory, err := buildInventory(workDir, knownHostsFile, req.SSHUser, hostArgs, req.Hosts)
	if err != nil {
		return nil, fmt.Errorf("apply: inventory: %w", err)
	}
	stdout, exitCode := e.runRecorded(ctx, rec, inventory, playbookPath, req.CheckOnly)
	res.finish(stdout, exitCode)
	return res, nil
}

// refuse finishes res as refused for reason.
func (res *Result) refuse(reason string) (*Result, error) {
	res.Status = StatusRefused
	res.RefusalReason = reason
	res.FinishedAt = time.Now()
	return res, nil
}

// runRecorded runs ansible, streaming its output into rec (when there
// is one), then flushes and closes the recording.
func (e *Engine) runRecorded(ctx context.Context, rec Recorder, inventory, playbookPath string, checkOnly bool) (string, int) {
	record := func(b []byte) {
		if rec != nil {
			_ = rec.AppendOut(b)
		}
	}
	stdout, exitCode, _ := runAnsible(ctx, e.AnsibleBin, inventory, playbookPath, checkOnly, nil, record)
	if rec != nil {
		_ = rec.Flush(ctx)
		_ = rec.Close(context.Background())
	}
	return stdout, exitCode
}

// refuseOr returns err when set, else refuses res for reason.
func (res *Result) refuseOr(reason string, err error) (*Result, error) {
	if err != nil {
		return nil, err
	}
	return res.refuse(reason)
}

// finish records ansible's outcome on res.
func (res *Result) finish(stdout string, exitCode int) {
	res.ExitCode = exitCode
	if per := parsePerHost(stdout); per != nil {
		res.PerHost = per
	}
	res.Status = StatusFailed
	if exitCode == 0 {
		res.Status = StatusSucceeded
	}
	res.FinishedAt = time.Now()
}

// vetPlaybook reads the playbook (it must live inside playbooks_path) and
// runs the lint gate, recording the findings on res. A refusal reason
// means the apply must not run.
func vetPlaybook(workDir string, req Request, res *Result) (path, refusal string, err error) {
	path, content, ok := readPlaybook(workDir, req)
	if !ok {
		return "", RefusalBadPlaybook, nil
	}
	findings, err := LintPlaybook(content, req.MirrorsAllow, req.DenyPatterns)
	if err != nil {
		return "", "", fmt.Errorf("apply: lint: %w", err)
	}
	res.LintFindings = findings
	if anyFatal(findings) {
		return "", RefusalLintFailed, nil
	}
	return path, "", nil
}

// writeSSHMaterial writes known_hosts and each host's key material and
// returns the ansible ssh args per host. refused is a cert-mint failure.
func writeSSHMaterial(ctx context.Context, req Request, workDir string) (knownHostsFile string, hostArgs map[string]string, refused bool, err error) {
	knownHostsFile = workDir + "/known_hosts"
	if err := writeFileSecure(knownHostsFile, []byte(req.KnownHosts+"\n"), 0o600); err != nil {
		return "", nil, false, fmt.Errorf("apply: known_hosts: %w", err)
	}
	hostArgs, refused, err = sshHostArgs(ctx, req, workDir, knownHostsFile)
	return knownHostsFile, hostArgs, refused, err
}

// readPlaybook resolves the playbook inside the clone's playbooks_path
// and reads it; ok is false when it escapes that root or is unreadable.
func readPlaybook(workDir string, req Request) (path string, content []byte, ok bool) {
	playbooksRoot := filepath.Clean(filepath.Join(workDir, "repo", req.PlaybooksPath))
	path = filepath.Clean(filepath.Join(playbooksRoot, req.Playbook))
	if !strings.HasPrefix(path, playbooksRoot+string(os.PathSeparator)) {
		return "", nil, false
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return "", nil, false
	}
	return path, content, true
}

// anyFatal reports whether a lint finding blocks the apply.
func anyFatal(findings []LintFinding) bool {
	for _, f := range findings {
		if f.Fatal {
			return true
		}
	}
	return false
}

// startRecorder opens the apply's recording; nil when there is no
// recorder or it could not be created.
func (e *Engine) startRecorder(req Request, fullRev string) Recorder {
	if e.NewRecorder == nil {
		return nil
	}
	rec, _ := e.NewRecorder(req.ApplyID, map[string]any{
		"kind": "artifact_apply", "apply_id": req.ApplyID, "resource_id": req.ResourceID,
		"agent_id": req.AgentID, "playbook": req.Playbook, "git_rev": fullRev,
		"host_group": req.HostGroup, "check_only": req.CheckOnly, "hosts": req.Hosts,
	})
	return rec
}

// sshHostArgs writes each host's SSH material (a minted CA cert with the
// key, or one static key) and returns the ansible ssh args per host.
// refused is a cert-mint failure.
func sshHostArgs(ctx context.Context, req Request, workDir, knownHostsFile string) (args map[string]string, refused bool, err error) {
	args = map[string]string{}
	baseArgs := "-o BatchMode=yes -o StrictHostKeyChecking=yes -o UserKnownHostsFile=" + knownHostsFile
	for _, h := range req.Hosts {
		var auth string
		switch {
		case req.CAMint != nil:
			auth, refused, err = mintHostCert(ctx, req, workDir, h)
			if refused || err != nil {
				return nil, refused, err
			}
		case req.StaticKeyPEM != "":
			keyFile := filepath.Join(workDir, "static-key.pem")
			if err := writeFileSecure(keyFile, []byte(req.StaticKeyPEM), 0o600); err != nil {
				return nil, false, fmt.Errorf("apply: key write: %w", err)
			}
			auth = " -o IdentityFile=" + keyFile + " -o IdentitiesOnly=yes"
		default:
			return nil, false, errors.New("apply: no SSH auth material (CAMint or StaticKeyPEM required)")
		}
		args[h] = baseArgs + auth
	}
	return args, false, nil
}

// mintHostCert mints and writes a CA cert for host h, with the key, and
// returns the ssh options that use them.
func mintHostCert(ctx context.Context, req Request, workDir, h string) (auth string, refused bool, err error) {
	certPEM, err := req.CAMint.Mint(ctx, req.SSHUser, h, req.CertTTL)
	if err != nil {
		return "", true, nil
	}
	certFile := filepath.Join(workDir, "cert-"+sanitize(h)+".pem")
	if err := writeFileSecure(certFile, certPEM, 0o600); err != nil {
		return "", false, fmt.Errorf("apply: cert write: %w", err)
	}
	keyFile := filepath.Join(workDir, "key-"+sanitize(h)+".pem")
	if err := writeFileSecure(keyFile, []byte(req.StaticKeyPEM), 0o600); err != nil {
		return "", false, fmt.Errorf("apply: key write: %w", err)
	}
	return " -o CertificateFile=" + certFile + " -o IdentityFile=" + keyFile + " -o IdentitiesOnly=yes", false, nil
}

func writeFileSecure(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		return err
	}
	return f.Chmod(mode)
}

func sanitize(s string) string {
	return strings.NewReplacer("/", "_", ":", "_", " ", "_").Replace(s)
}
