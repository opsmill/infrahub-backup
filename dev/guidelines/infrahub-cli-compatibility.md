# Compatibility with older Infrahub commands

The operations tools ship independently of Infrahub. A user can install the latest
tool while the deployment still runs an earlier release. When a command changes, check
what the target container supports, keep the old invocation for deployments that need it,
and test both forms.

For example, `infrahub-taskmanager flush flow-runs` checks `infrahub tasks flush flow-runs --help`
in the task worker before deleting anything. Older workers accept `--days-to-keep` and
`--batch-size`. From Infrahub 1.13, the task manager controls retention. The tool omits
both flags and warns if the operator supplied those arguments. The
[compatibility tests](../../src/internal/app/taskmanager_test.go) use help output from both versions.

Distinguish a missing command from a command that failed during execution.
`infrahub-backup` falls back to an embedded script when `infrahubctl task list` returns
`No such command`. If a cleanup command starts and then fails, report the error.
Retrying with a different command could repeat an operation that already deleted data.
