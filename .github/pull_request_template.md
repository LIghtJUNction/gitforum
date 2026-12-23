## Summary / 改动

Describe the problem, the change, and why it belongs in GitForum.

## Verification / 验证

- Actual tests and commands:
- Results, relevant environment, and unverified behavior:
- Reproduction or screenshots for user-visible changes (if applicable):

Use isolated test repositories and mock HTTP for GitHub writer changes. Keep contributor source changes separate from real posts/comments; verify paths, content schema, escaping, identity, retry/idempotency and rejected unauthorized writes. Do not publish private user content, author keys, service tokens or production configuration.

## Compatibility and risk

Document affected behavior, failure cases, migration or rollback needs. Use synthetic fixtures and redact sensitive information.

- [ ] Focused change; existing licenses and notices preserved.
- [ ] Relevant checks run, or remaining checks clearly identified.
- [ ] No credentials, private content, generated output, or unrelated changes.
