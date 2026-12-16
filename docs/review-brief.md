# Independent review brief

This is a scope and reproduction guide. No independent audit is claimed.

Record the exact Git tree, Go toolchain, target systems and dependencies reviewed. Use disposable repositories with generated test keys. Include old-format fixtures, a new encrypted plan for each supported cipher and a plan with encryption disabled. Never attach credentials, real filenames, private identities or customer data to findings.

| Area | Source and expected properties |
| --- | --- |
| Master key and offline identity | Review [vault creation and recovery](../internal/vault/vault.go), identity serialization, header binding, fingerprint validation, randomness and compatibility. |
| Phrase recovery | Examine the [phrase envelope](../internal/vault/phrase_recovery.go), KDF parameters, authenticated header binding and the exposure of weak phrases to offline guessing. Confirm a fresh machine can recover with each enabled method. |
| Object protection | Review [domain separation and framing](../internal/vault/crypto.go), nonce handling, keys for SQL staging, mode selection and rejection of modified data. The off mode provides no confidentiality. |
| Backup publication | Trace [object validation](../internal/engine/objects.go) and commit ordering. Check partial reads, interruption, restore metadata, temporary plaintext, deduplication leakage and legacy decoding. |
| Recovery and retention | Review [repair](../internal/maint/repair.go) against missing or inconsistent copies, stale history, interrupted writes, concurrent change and expired points. Distinguish authenticated content from proof that the newest point is present. |

## Requested evidence

1. Reproduce the [local tests](testing.md) and document the commands, platform and omitted checks.
2. Review key lifecycle, protocol assumptions, dependency versions and privilege boundaries. Identify what an untrusted destination, compromised account or lost local state can affect.
3. For each finding, document affected versions, preconditions, impact, recommended changes and a regression test with synthetic data.
4. Retest corrections, list outstanding risks and report the scope of any assurance separately from application test results. Follow the project’s private security reporting process.
