# Billing fixtures

These pages follow the documented response shapes of the OpenAI
[organization costs](https://developers.openai.com/api/reference/resources/admin/subresources/organization/subresources/usage/methods/costs)
endpoint and the Anthropic
[cost report](https://platform.claude.com/docs/en/api/beta/organization/cost_report/retrieve)
endpoint. Both sets of fixtures are synthetic. Run the [pagination tests](../polling_test.go)
from the repository root to verify the imported daily amounts without
connecting to a billing account.

```sh
go test -count=1 -run '^Test(OpenAI|Anthropic)ReportReadsEveryPageIntoExactDailyLines$' ./internal/usage/billing/source
```

Each source has two pages linked by `has_more` and `next_page`. The pages hold
an empty bucket, which records an invoiced zero for its day, and null line
items, descriptions and cost types, which read as `unspecified`. A null
Anthropic `workspace_id` is the `default` workspace. Amounts such as `0.1`,
`1234.5678901234` and `0.0000000001` would lose precision as floats, and the
Anthropic fixtures report cents as strings using uppercase `"USD"` on page 1 and
the first entry of page 2 and lowercase `"usd"` on the second entry of page 2.
