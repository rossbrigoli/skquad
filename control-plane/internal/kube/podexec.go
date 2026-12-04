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
	baseURL   string // https://<api-server>
	wsBaseURL string // wss://<api-server>
	namespace string
	token     string
	dialer    *websocket.Dialer
	client    *http.Client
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
		baseURL:   base,
		wsBaseURL: wsBase,
		namespace: cfg.K8sNamespace,
		token:     strings.TrimSpace(string(token)),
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

// RunningPodForAgent returns the name of one Running pod labeled with
// the agent id, or ErrNoRunningPod.
func (p *AgentPodExec) RunningPodForAgent(ctx context.Context, agentID string) (string, error) {
	apiURL := fmt.Sprintf("%s/api/v1/namespaces/%s/pods?labelSelector=%s%%3D%s",
		p.baseURL, p.namespace, LabelAgentID, url.QueryEscape(agentID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", bearerPrefix+p.token)
	resp, err := p.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("podexec: list pods: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("podexec: list pods: HTTP %d", resp.StatusCode)
	}
	var list podList
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return "", fmt.Errorf("podexec: decode pods: %w", err)
	}
	for _, item := range list.Items {
		if item.Status.Phase == "Running" {
			return item.Metadata.Name, nil
		}
	}
	return "", ErrNoRunningPod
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
func (p *AgentPodExec) ExecInAgentPod(ctx context.Context, agentID string, cmd []string, stdin io.Reader, stdout, stderr io.Writer) error {
	pod, err := p.RunningPodForAgent(ctx, agentID)
	if err != nil {
		return err
	}
	q := url.Values{}
	q.Set("container", agentContainerName)
	q.Set("stdin", fmt.Sprintf("%t", stdin != nil))
	q.Set("stdout", "true")
	q.Set("stderr", "true")
	q.Set("tty", "false")
	for _, c := range cmd {
		q.Add("command", c)
	}
	wsURL := fmt.Sprintf("%s/api/v1/namespaces/%s/pods/%s/exec?%s",
		p.wsBaseURL, p.namespace, url.PathEscape(pod), q.Encode())

	conn, resp, err := p.dialer.Dial(wsURL, http.Header{"Authorization": []string{bearerPrefix + p.token}})
	if err != nil {
		if resp != nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			resp.Body.Close()
			return fmt.Errorf("podexec: dial exec: %v: %s", err, string(body))
		}
		return fmt.Errorf("podexec: dial exec: %w", err)
	}
	defer conn.Close()

	// stdin writer goroutine: frame each chunk with channel 0, then a
	// zero-length frame to signal EOF (k8s stream protocol).
	stdinDone := make(chan error, 1)
	if stdin != nil {
		go func() {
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
		}()
	} else {
		close(stdinDone)
	}

	// Read loop until the server closes; collect the status frame.
	var status *execStatus
	var stderrBuf bytes.Buffer
	stderrCapture := stderr
	if stderrCapture == nil {
		stderrCapture = &stderrBuf
	}
	for {
		_, data, rerr := conn.ReadMessage()
		if rerr != nil {
			if websocket.IsCloseError(rerr, websocket.CloseNormalClosure, websocket.CloseGoingAway) || rerr == io.EOF {
				break
			}
			// Connection closed by server after command completion is
			// normal; treat abrupt closes after a Success status as fine.
			if status != nil {
				break
			}
			return fmt.Errorf("podexec: read stream: %w", rerr)
		}
		if len(data) == 0 {
			continue
		}
		switch data[0] {
		case streamStdout:
			if stdout != nil {
				if _, werr := stdout.Write(data[1:]); werr != nil {
					return fmt.Errorf("podexec: stdout: %w", werr)
				}
			}
		case streamStderr:
			if _, werr := stderrCapture.Write(data[1:]); werr != nil {
				return fmt.Errorf("podexec: stderr: %w", werr)
			}
		case streamError:
			var st execStatus
			if json.Unmarshal(data[1:], &st) == nil && st.Status != "" {
				status = &st
			}
		}
	}
	if err := <-stdinDone; err != nil {
		return fmt.Errorf("podexec: stdin: %w", err)
	}
	if status != nil && status.Status == "Failure" {
		msg := status.Message
		if msg == "" {
			msg = strings.TrimSpace(stderrBuf.String())
		}
		return fmt.Errorf("podexec: command failed: %s", msg)
	}
	return nil
}
