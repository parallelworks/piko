# Linux login-node verification

Use a phase 3 build and a disposable workspace on each **real** RHEL/Rocky 8 and 9 login node and Ubuntu 24.04 host available to you. Test the home/workspace filesystems the site actually provides. Do not install bubblewrap, change site policy or enable namespaces for this check.

1. Record the `pw` build revision, OS release, kernel (`uname -r`), architecture (`uname -m`), and, if installed, `bwrap --version`. From the workspace, use `findmnt -T "$HOME" -n -o FSTYPE` and `findmnt -T "$PWD" -n -o FSTYPE` to record filesystem types without disclosing paths.
2. Run `pw code sandbox -- sh -c 'printf "%s:%s\n" "$PW_SANDBOX" "$PW_SANDBOX_NETWORK_DISABLED" > sample && cat sample'`. Record the selected tier and limits on stderr, the output, and whether the write succeeded. `--print -- touch dry-run` should report the target without creating `dry-run`.
3. In a local auto-mode agent session and a web turn, check `/status`. Ask Bash to perform the same workspace operation; record the reported tier and any approval or refusal. Use the Bash tool, not the terminal user's `!` shortcut. If the site permits, repeat the workspace operation in a disposable scratch directory explicitly approved for the session.
4. In a disposable user configuration on a host reporting only partial protection, test `{"sandbox":{"requireFullForWeb":true}}`. A local agent turn should still use the available tier; a web turn must refuse without creating its sample file. Repeat with `{"sandbox":{"required":true}}`: both turns must refuse. Use a different filename for each check.

Return the revision and one row per host/filesystem: OS and kernel, architecture, home/workspace filesystem, backend, CLI result, local result, web result, strict-policy results. Redact site identifiers. Mark NFS, GPFS or Lustre combinations not available as **not tested**; container and cross-build results do not establish host behavior.
