# tests

Tests that span more than one component. Each component's own unit tests
live in its folder (for example `control-plane/internal/.../*_test.go`,
`agent-runtime/tests/`, `web/src/**/*.test.ts`).

| Folder | What it covers | How CI runs it |
| --- | --- | --- |
| [`integration/`](integration) | Fast cross-component smoke tests: the contracts between the control plane, the agent runtime and the operator, and Helm renders that keep the runtime and gateway wiring intact. They use fakes and `helm template`, not a live cluster. | `python3 -m unittest discover -s tests/integration` |
| [`scripts/`](scripts) | Unit tests for the Python helpers in [`scripts/`](../scripts/README.md). | `python -m pytest tests/scripts -q --cov=scripts` (coverage floor 90%) |

## Running locally

```bash
pip install -e agent-runtime                         # the smoke tests import the runtime
python3 -m unittest discover -s tests/integration   # needs helm on PATH
python -m pytest tests/scripts -q                    # needs pytest
```

Checks against a running install (network bypass, secret custody, grant
revocation) are in
[`scripts/security-drills`](../scripts/security-drills).
