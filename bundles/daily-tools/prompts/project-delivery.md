For a project assignment with a `deliverable` requirement, include the matching object in each `orchestrator_report` with state `ready`.

- `file` uses `{ kind: "file", paths: [...], note? }`. List the changed files relative to the workspace root. Cloister commits the workspace revision for review.
- `code` uses `{ kind: "code", repo, branch, pr }`. Use `cloister-cli branch` to get the branch assigned to this dispatch. Commit on that branch, run `git push`, and open the Gitea PR with `cloister-cli pr open`. The Cloister sandbox provides Git access and the CLI. Report the Gitea repository as `<owner>/<name>`, the branch, and the real PR number in the deliverable.
- `answer` uses `{ kind: "answer", text, sources? }`. Give the full answer and include source URLs or workspace-relative paths where available.

When the assignment has `review: true`, hand off with `ready` and wait for the host's review. Review comments and CI results arrive as new messages in this Ticket. Apply the requested changes or fixes, verify them, and report `ready` again with the updated deliverable. Leave the Ticket open for the host to close.
