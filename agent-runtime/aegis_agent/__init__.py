"""AegisForge Python agent runtime.

The runtime is stateless and untrusted: it owns no database, no model
credentials, no GitHub token and no host shell. Every model call and every
tool call is made as an HTTP request to the Go control plane authenticated
with a per-run capability token. See ``docs/AGENT_PROTOCOL.md`` (v1).
"""

__version__ = "1.0.0"
