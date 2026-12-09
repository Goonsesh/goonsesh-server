# goonsesh-server

Goonsesh Server is the desktop app of goonsesh.com, a fork of Stash.

## No personal names, ever

Never write a person's name, handle or e-mail address anywhere in this repository: not in code,
comments, tests, UI text, docs, commit messages, branch, tag or file names, and not in pull request
text.

- Do not record who asked for a change and do not quote anyone. A dated "Name 2026-12-09: ..." note
  is exactly the style that is forbidden. State the reason instead, in neutral English: what was
  wrong or wanted, and why.
- Commits are authored as the identity configured in this repository (Goonsesh). Do not change it.
- A local git hook refuses commits and pushes that contain a forbidden name. Never bypass it (no
  `--no-verify`). When it refuses, reword the comment or message.
- Names that belong to upstream Stash (its authors in the history, the name lists in
  `scripts/test_db_generator`) are not ours to edit.
