# Access boundary compatibility notices

`updateUrlConfig` has been retired and now fails closed without opening any
database or executing SQL. It returns a fixed error directing callers to
`datatug query run` and never interpolates command inputs, connection strings,
passwords, or SQL text.

For `db copy`, the release carrying its remote-target notice starts a minimum
two-week published warning period. A source commit or a local test does not
start that period. Release notes must record the first published version and
date before a later release gates remote copy targets.

`db copy` prints a fixed notice for remote database targets, including BigQuery
load-job recovery. It preserves existing copy and recovery behavior. Local file
targets and recognized loopback endpoints do not receive the notice. Ambiguous
non-file destinations receive the notice conservatively; that classification is
not an authorization decision or an endpoint validator.

Remote target writes have no access grant or deadline. They provide accident
prevention only, bounded by the credential the process can reach. A shell-capable
agent sharing that OS account can also use that credential. After the warning
period a future release will require an explicit
`--confirm-write-target=<database>` for remote destinations and refuse
Space-recorded targets. **That flag is not available in this release.** Local
files and loopback destinations keep their existing carveout.

The notices contain fixed text only. They never interpolate a connection URL,
database name, password, query, or command. Neither notice changes `--no-policies`,
the default read posture, explicit local file writes, or copy source selection.
