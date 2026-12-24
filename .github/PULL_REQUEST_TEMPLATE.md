## Change

<!-- Explain the problem and resulting behavior. -->

## Contributor License Agreement

- [ ] I have read and agree to the [Contributor License Agreement](https://github.com/tyk-swe/olp/blob/main/CLA.md), including that the project owner may relicense or commercially license my contribution, and I am legally authorized to submit this change

## Validation

<!-- `make setup` (or `make hooks`) installs `.githooks/pre-commit` for fast staged-file formatting, lint, and contract freshness checks; run `make check` and `make test` for full local verification. -->

- [ ] `make check` passes
- [ ] New or changed tests assert behavior only, pin no outside fact without a cited source and date, and bug fixes carry a regression test in the existing mapped test file
- [ ] `make test` passes, tests stay fast, and each new test sits in the cheapest tier that can catch the failure
- [ ] Ran the affected service or browser behavior directly and recorded the command and output
- [ ] Regenerated affected API contracts with `make api`
- [ ] Included screenshots for visible console changes
- [ ] New migrations are forward-only and sequential
- [ ] Updated Helm values, schema, and templates together when deployment configuration changed
- [ ] New provider/protocol/media behavior includes conformance, limits, pricing/coverage, failure/privacy, and recovery evidence
