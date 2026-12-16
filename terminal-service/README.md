# terminal-service

Governed SSH for agents. It runs in the optional `skquad-terminal` quarantine
namespace and does the SSH work for the tool gateway's `ssh` driver. All SSH
credential material stays in this namespace: agents never hold keys, and
only the tool gateway can reach the service.

The design is in [`docs/tool-gateway.md`](../docs/tool-gateway.md) (sections
6.6 and 6.7).

## What it does

- **Commands and sessions.** One-shot commands (`/v1/exec`) and interactive
  PTY sessions (`/v1/sessions`). Host keys are always verified, every call
  has a hard timeout, and the client never opens scp, sftp or port-forwarding
  channels.
- **Short-lived certificates.** With a step-ca issuer configured, each
  connection uses an OpenSSH user certificate minted for that call, so there
  is no long-lived key to leak.
- **Change artifacts, not keystrokes.** Changes to hosts go through
  `/v1/applies`: an Ansible playbook runs only if its git revision is
  reachable from the resource's registered default branch (merging is the
  human approval), it passes the lint gate, and every host it touches is in
  an approved host group.
- **Drift checks.** The same image runs as a CronJob with the `drift-check`
  argument. It runs `ansible-playbook --check` (no changes) per resource and
  host group, and reports hosts that are off the approved state to the
  control plane, which sends the owner a digest.
- **Recordings.** Sessions are recorded as framed JSONL, to S3-compatible
  storage or a local directory.

## API

Every `/v1` route needs `Authorization: Bearer <internal token>`. A
NetworkPolicy admits only the tool gateway, and the token is a second layer.

| Route | Purpose |
| --- | --- |
| `GET /healthz`, `GET /readyz` | Probes. |
| `POST /v1/exec` | Run one command on a host. |
| `POST /v1/sessions` | Open an interactive session. |
| `POST /v1/sessions/{id}/send`, `GET /v1/sessions/{id}/events`, `POST /v1/sessions/{id}/kill` | Send input, stream output, end the session. |
| `POST /v1/applies` | Start an approved playbook run. |
| `GET /v1/applies/{id}` | Read a run's status and result. |

## Configuration

| Variable | Default | Meaning |
| --- | --- | --- |
| `SKQUAD_TERMINAL_INTERNAL_TOKEN` | required | Token the tool gateway presents. |
| `SKQUAD_TERMINAL_PORT` | `8091` | Listen port. |
| `SKQUAD_TERMINAL_MAX_SESSIONS` | `8` | Concurrent interactive sessions. |
| `SKQUAD_TERMINAL_SESSION_IDLE_TIMEOUT_SECONDS` | `1800` | Idle session timeout. |
| `SKQUAD_TERMINAL_MAX_APPLIES` | `16` | Concurrent applies. |
| `SKQUAD_STEP_CA_URL`, `SKQUAD_STEP_CA_OTT` | empty | step-ca endpoint and one-time token for user certificates. |
| `SKQUAD_RECORDING_S3_ENDPOINT`, `_BUCKET`, `_ACCESS_KEY`, `_SECRET_KEY`, `_REGION` | empty, `skquad-terminal-recordings`, empty, empty, `us-east-1` | S3-compatible recording storage. |
| `SKQUAD_RECORDING_LOCAL_DIR` | empty | Local recording directory, used when no S3 endpoint is set. |

Drift-check mode (`terminal-service drift-check`) also reads:

| Variable | Default | Meaning |
| --- | --- | --- |
| `SKQUAD_CP_URL` | required | Control plane internal URL. |
| `SKQUAD_DRIFT_INGEST_TOKEN` | required | Bearer for the control plane's drift ingest route. |
| `SKQUAD_DRIFT_PLAYBOOK` | `site.yml` | Playbook to check. |
| `SKQUAD_DRIFT_CHECK_TIMEOUT_SECONDS` | `600` | Timeout of one check run. |
| `SKQUAD_DRIFT_CERT_TTL_SECONDS` | `900` | Lifetime of the certificate used for the check. |
| `SKQUAD_DRIFT_SSH_KEY_FILE` | empty | SSH key file, when no step-ca issuer is used. |

The Helm chart sets these from the `terminalService` values; see
[`charts/skquad`](../charts/skquad/README.md).

## Layout

```text
cmd/terminal/       the service binary; also the drift-check entrypoint
internal/httpapi/   the /v1 API and its token check
internal/sshexec/   SSH commands and PTY sessions
internal/caclient/  step-ca certificate client
internal/apply/     playbook apply: revision, lint and host-group checks
internal/drift/     check-mode drift runner
internal/recorder/  session recordings
```

## Build and test

```bash
go vet ./...
go test ./...
docker build terminal-service              # from the repo root
```
