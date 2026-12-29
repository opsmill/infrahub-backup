# Compatibility with older Infrahub commands

The operations tools ship independently of Infrahub. A user can install the latest
tool while the deployment still runs an earlier release. When a command changes, check
what the target container supports, keep the old invocation for deployments that need it,
and test both forms. If the command deletes data, check before you run it.

Distinguish a missing command from a command that failed during execution. Use a fallback
only when the command is missing. If a cleanup command starts and then fails, report the
error. Retrying with a different command could repeat an operation that already deleted data.
