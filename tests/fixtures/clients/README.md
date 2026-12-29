# Recorded compatible Chat sessions

Captured on 2026-12-02 from Claude Code 2.1.334 and Gemini CLI 0.72.0 at the
HTTP ingress of a local gateway. The published transformed route
`compatible-fixture` used the Chat Completions endpoint in
`tests/harness/vendor`. Both clients used a temporary workspace containing
`note.txt` with the line `the sample is indigo`. System prompts, tool and
parameter descriptions, workspace paths and identity values were replaced
with invented text. Request fields, tool arguments and result flags were kept.

Run the [protocol regression](../../../internal/domain/protocols/generation_test.go)
from the repository root to replay the recorded requests. The original
client versions above describe the capture. The [code-mode fixture
lanes](../../../docs/develop/qualification.md#code-mode-qualification) run
installed clients separately.

```sh
go test -count=1 -run '^TestRecordedClientRequestsAgainstCompatibleChat$' ./internal/domain/protocols
```

Claude Code ran with `MAX_THINKING_TOKENS=0` and sent the initial request and
a second request containing a successful read and a failed one.

```sh
claude --bare --model compatible-fixture --tools Read --allowedTools Read \
  --permission-mode default --system-prompt 'Read the fixture files.' \
  -p 'fixture read: note.txt and missing-note.txt' --output-format json
```

Gemini CLI used the route alias from the [client guide](../../../docs/use/clients.md#gemini-cli)
with `tools.core` set to `["read_file"]`. The greeting returned the fixture
answer. In the original capture, the second command received a function call,
read the file, and received a 400 when it replayed the call with a synthetic
`thoughtSignature`. The protocol regression test verifies that translation to Chat Completions
drops `thoughtSignature`, preserves the paired call and result, and succeeds
against the fixture vendor.

```sh
gemini --skip-trust --model compatible-fixture -p 'Return a greeting.' --output-format json
gemini --skip-trust --model compatible-fixture -p 'fixture read: note.txt' --output-format json
```
