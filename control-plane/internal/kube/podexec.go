// S-332: pod exec for the Workspace explorer.
//
// The control-plane runs commands inside a running agent pod through the
// Kubernetes exec subresource — the same mechanism kubectl exec uses —
// so file access needs no runtime-image changes and no sidecar. The exec
// API is a WebSocket upgrade (v4.channel.k8s.io): every frame carries a
// one-byte channel prefix (0 stdin, 1 stdout, 2 stderr, 3 error-status).
//
// Callers pass commands as argv (never a shell string): the file
// handlers in httpapi/workspace_files.go build fixed argv lists, so
// user-supplied paths can never be interpreted as shell.

package kube

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/gorilla/websocket"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
)

// ErrNoRunningPod means the agent has no Running pod right now (idle
// agents are scaled to zero); the workspace is on the PVC and will be
// there when the agent wakes.
var ErrNoRunningPod = errors.New("kube: no running pod for agent")

// agentContainer mirrors operator agentContainerName.
const agentContainerName = "agent"

// exec channel bytes (k8s.io/apimachinery util/proxy StreamProtocol).
const (
	streamStdin  byte = 0
	streamStdout byte = 1
	streamStderr byte = 2
	streamError  byte = 3
)

// AgentPodExec resolves an agent's Running pod by the operator's
// skquad.io/agent-id label and runs argv commands inside its agent
// container.
type AgentPodExec struct {
	baseURL      string // https://<api-server>
	wsBaseURL    string // wss://<api-server>
	namespace    string
	groupVersion string // e.g. skquad.io/v1 (workspace lease patches)
	token        string
	dialer       *websocket.Dialer
	client       *http.Client
}

func NewAgentPodExec(cfg *config.Config) (*AgentPodExec, error) {
	token, err := os.ReadFile(cfg.K8sTokenFile)
	if err != nil {
		return nil, fmt.Errorf("podexec: read token: %w", err)
	}
	client, err := newK8sHTTPClient(cfg)
	if err != nil {
		return nil, err
	}
	tlsCfg, err := newK8sTLSConfig(cfg)
	if err != nil {
		return nil, err
	}
	if tlsCfg == nil {
		tlsCfg = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	base := strings.TrimRight(cfg.K8sAPIBase, "/")
	wsBase := strings.Replace(base, "https://", "wss://", 1)
	wsBase = strings.Replace(wsBase, "http://", "ws://", 1)
	return &AgentPodExec{
		baseURL:      base,
		wsBaseURL:    wsBase,
		namespace:    cfg.K8sNamespace,
		groupVersion: cfg.K8sGroupVersion,
		token:        strings.TrimSpace(string(token)),
		dialer: &websocket.Dialer{
			Subprotocols:    []string{"v4.channel.k8s.io"},
			TLSClientConfig: tlsCfg,
		},
		client: client,
	}, nil
}

// podList is the minimal shape of a pod collection listing.
type podList struct {
	Items []struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Status struct {
			Phase string `json:"phase"`
		} `json:"status"`
	} `json:"items"`
}

// agentCRAPI addresses Agent CRs in one namespace of the API server.
type agentCRAPI struct {
	client       *http.Client
	baseURL      string
	token        string
	groupVersion string
	namespace    string
}

// workloadNamespace reads status.workloadNamespace (stamped by the
// operator) off the Agent CR, so pod lookups happen in the squad
// namespace where the agent actually runs instead of the control-plane
// namespace. Agents managed by an operator that predates the field fall
// back to fallback (the historical behaviour). Shared by AgentPodExec
// and PodRestarter — both address agent pods by label and were broken
// the same way: a squad-namespaced pod is invisible in skquad-system.
// The fallback is the CR namespace itself.
func (api agentCRAPI) workloadNamespace(ctx context.Context, agentID string) string {
	fallback := api.namespace
	apiURL := fmt.Sprintf("%s/apis/%s/namespaces/%s/agents/agent-%s", api.baseURL, api.groupVersion, api.namespace, url.PathEscape(agentID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return fallback
	}
	req.Header.Set("Authorization", bearerPrefix+api.token)
	resp, err := api.client.Do(req)
	if err != nil {
		return fallback
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fallback
	}
	var cr struct {
		Status struct {
			WorkloadNamespace string `json:"workloadNamespace"`
		} `json:"status"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&cr); err != nil {
		return fallback
	}
	if strings.TrimSpace(cr.Status.WorkloadNamespace) == "" {
		return fallback
	}
	return cr.Status.WorkloadNamespace
}

// RunningPodForAgent returns the namespace and name of one Running pod
// labeled with the agent id, or ErrNoRunningPod. The pod namespace is
// resolved from the Agent CR (agents run in their squad namespace).
func (p *AgentPodExec) RunningPodForAgent(ctx context.Context, agentID string) (string, string, error) {
	namespace := agentCRAPI{client: p.client, baseURL: p.baseURL, token: p.token, groupVersion: p.groupVersion, namespace: p.namespace}.workloadNamespace(ctx, agentID)
	apiURL := fmt.Sprintf("%s/api/v1/namespaces/%s/pods?labelSelector=%s%%3D%s",
		p.baseURL, namespace, LabelAgentID, url.QueryEscape(agentID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Authorization", bearerPrefix+p.token)
	resp, err := p.client.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("podexec: list pods: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("podexec: list pods: HTTP %d", resp.StatusCode)
	}
	var list podList
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return "", "", fmt.Errorf("podexec: decode pods: %w", err)
	}
	for _, item := range list.Items {
		if item.Status.Phase == "Running" {
			return namespace, item.Metadata.Name, nil
		}
	}
	return "", "", ErrNoRunningPod
}

// execStatus is the JSON on the error channel when the stream closes.
type execStatus struct {
	Status  string `json:"status"`
	Message string `json:"message"`
	Reason  string `json:"reason"`
	Code    int    `json:"code"`
}

// ExecInAgentPod runs cmd (argv, no shell) in the agent's Running pod,
// wiring stdin (when non-nil, closed after copy), stdout and stderr.
// A non-zero exit surfaces an error including the stderr/status message.
//
// Split into dialExec / pumpStdin / readStream helpers to keep each
// function's cognitive complexity within limits (S3776); behaviour is
// unchanged from the original monolith.
func (p *AgentPodExec) ExecInAgentPod(ctx context.Context, agentID string, cmd []string, stdin io.Reader, stdout, stderr io.Writer) error {
	namespace, pod, err := p.RunningPodForAgent(ctx, agentID)
	if err != nil {
		return err
	}
	conn, err := p.dialExec(namespace, pod, cmd, stdin != nil)
	if err != nil {
		return err
	}
	defer conn.Close()

	stdinDone := make(chan error, 1)
	if stdin != nil {
		pumpStdin(conn, stdin, stdinDone)
	} else {
		close(stdinDone)
	}

	var stderrBuf bytes.Buffer
	stderrCapture := stderr
	if stderrCapture == nil {
		stderrCapture = &stderrBuf
	}
	status, err := p.readStream(conn, stdout, stderrCapture)
	if err != nil {
		return err
	}
	if serr := <-stdinDone; serr != nil {
		return fmt.Errorf("podexec: stdin: %w", serr)
	}
	return execStatusError(status, stderrBuf)
}

// execStatusError converts a Failure status frame into an error, falling
// back to captured stderr when the API server sent no message.
func execStatusError(status *execStatus, stderrBuf bytes.Buffer) error {
	if status == nil || status.Status != "Failure" {
		return nil
	}
	msg := status.Message
	if msg == "" {
		msg = strings.TrimSpace(stderrBuf.String())
	}
	return fmt.Errorf("podexec: command failed: %s", msg)
}

// dialExec upgrades the exec subresource URL to a WebSocket connection.
func (p *AgentPodExec) dialExec(namespace, pod string, cmd []string, hasStdin bool) (*websocket.Conn, error) {
	q := url.Values{}
	q.Set("container", agentContainerName)
	q.Set("stdin", fmt.Sprintf("%t", hasStdin))
	q.Set("stdout", "true")
	q.Set("stderr", "true")
	q.Set("tty", "false")
	for _, c := range cmd {
		q.Add("command", c)
	}
	wsURL := fmt.Sprintf("%s/api/v1/namespaces/%s/pods/%s/exec?%s",
		p.wsBaseURL, namespace, url.PathEscape(pod), q.Encode())

	conn, resp, err := p.dialer.Dial(wsURL, http.Header{"Authorization": []string{bearerPrefix + p.token}})
	if err == nil {
		return conn, nil
	}
	if resp != nil {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		return nil, fmt.Errorf("podexec: dial exec: %v: %s", err, string(body))
	}
	return nil, fmt.Errorf("podexec: dial exec: %w", err)
}

// pumpStdin runs the stdin framing loop on its own goroutine;
// results land on stdinDone.
func pumpStdin(conn *websocket.Conn, stdin io.Reader, stdinDone chan<- error) {
	go pumpStdinLoop(conn, stdin, stdinDone)
}

// pumpStdinLoop frames stdin chunks with channel 0 and signals EOF with
// a zero-length frame (k8s stream protocol). Split out of the goroutine
// closure so S3776 counts it as one flat function.
func pumpStdinLoop(conn *websocket.Conn, stdin io.Reader, stdinDone chan<- error) {
	buf := make([]byte, 32*1024)
	for {
		n, rerr := stdin.Read(buf[1:])
		if n > 0 {
			frame := buf[:n+1]
			frame[0] = streamStdin
			if werr := conn.WriteMessage(websocket.BinaryMessage, frame); werr != nil {
				stdinDone <- werr
				return
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			stdinDone <- rerr
			return
		}
	}
	if werr := conn.WriteMessage(websocket.BinaryMessage, []byte{streamStdin}); werr != nil {
		stdinDone <- werr
		return
	}
	stdinDone <- nil
}

// readStream consumes frames until the server closes the connection,
// fanning stdout/stderr out and capturing the final status frame.
func (p *AgentPodExec) readStream(conn *websocket.Conn, stdout, stderrCapture io.Writer) (*execStatus, error) {
	var status *execStatus
	for {
		_, data, rerr := conn.ReadMessage()
		if rerr != nil {
			if isNormalStreamClose(rerr, status) {
				return status, nil
			}
			return nil, fmt.Errorf("podexec: read stream: %w", rerr)
		}
		var err error
		status, err = applyFrame(data, stdout, stderrCapture, status)
		if err != nil {
			return nil, err
		}
	}
}

// isNormalStreamClose reports whether a read error is an expected end of
// the exec stream. A connection closed by the server after command
// completion is normal; abrupt closes after a terminal status count as
// fine too.
func isNormalStreamClose(rerr error, status *execStatus) bool {
	if websocket.IsCloseError(rerr, websocket.CloseNormalClosure, websocket.CloseGoingAway) || rerr == io.EOF {
		return true
	}
	return status != nil
}

// applyFrame dispatches one channel-prefixed frame.
func applyFrame(data []byte, stdout, stderrCapture io.Writer, status *execStatus) (*execStatus, error) {
	if len(data) == 0 {
		return status, nil
	}
	switch data[0] {
	case streamStdout:
		if stdout != nil {
			if _, werr := stdout.Write(data[1:]); werr != nil {
				return status, fmt.Errorf("podexec: stdout: %w", werr)
			}
		}
	case streamStderr:
		if _, werr := stderrCapture.Write(data[1:]); werr != nil {
			return status, fmt.Errorf("podexec: stderr: %w", werr)
		}
	case streamError:
		var st execStatus
		if json.Unmarshal(data[1:], &st) == nil && st.Status != "" {
			return &st, nil
		}
	}
	return status, nil
}
