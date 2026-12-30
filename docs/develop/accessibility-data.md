# Usage, pricing, requests, Playground, jobs and exports

[Audit scope, priorities and coverage](accessibility.md)

## Level A and AA findings

### D03 · Deep trace rows lose their labels and overlap controls

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)** · **[SC 2.5.8 Target Size (Minimum) (AA)](https://www.w3.org/TR/WCAG22/#target-size-minimum)**

At 320 CSS px in Chromium, open a trace with 14 nested spans. Each level adds 1.1 rem of indentation. In this fixture the operation labels shrank to zero width from depth eight (root at zero), leaving users unable to distinguish them. The agent run waterfall shares the layout.

**Conditional target-size risk.** In a separate stress fixture of 11 nested requests with `invalid_api_key` statuses, the selection button fell to 1.2 px wide at depth six and zero at seven. At eight, the 21.6 px square disclosure overlapped the status button, failing the [spacing exception](https://www.w3.org/WAI/WCAG22/Understanding/target-size-minimum.html). Hit testing at its center returned the status button. Production request nesting to this depth was not verified.

Reduce indentation at narrow widths while preserving hierarchy ([G224](https://www.w3.org/WAI/WCAG22/Techniques/general/G224)). Move status below the operation when space runs out, wrap the name and reserve at least 24 × 24 CSS px for each control ([C42](https://www.w3.org/WAI/WCAG22/Techniques/css/C42)). Recheck both views with deep trees. Every row must remain distinguishable and each center must activate its own action.

[WaterfallTimeline.svelte:140–165](../../console/src/lib/components/waterfall/WaterfallTimeline.svelte#L140-L165) ·
[WaterfallTimeline.svelte:180–194](../../console/src/lib/components/waterfall/WaterfallTimeline.svelte#L180-L194) ·
[WaterfallTimeline.svelte:335–381](../../console/src/lib/components/waterfall/WaterfallTimeline.svelte#L335-L381) ·
[WaterfallTimeline.svelte:537–551](../../console/src/lib/components/waterfall/WaterfallTimeline.svelte#L537-L551) ·
[TraceWaterfallPage.svelte:170–180](../../console/src/lib/features/usage/traces/TraceWaterfallPage.svelte#L170-L180) ·
[RunDetailPage.svelte:223–235](../../console/src/lib/features/agents/activity/RunDetailPage.svelte#L223-L235) ·
[WaterfallTimeline.svelte:397–415](../../console/src/lib/components/waterfall/WaterfallTimeline.svelte#L397-L415)

### D04 · Partially priced traffic looks fully priced without color

**[SC 1.4.1 Use of Color (A)](https://www.w3.org/TR/WCAG22/#use-of-color)**

A subtotal can coexist with an unpriced attempt because the queries aggregate cost and the warning flag independently. Compare rows with the same numeric cost and different `unpriced` flags, then inspect a mixed trace. At 1280 and 320 CSS px in Chromium fixtures, both rows read `$0.0042`. Only the color changed from `#0a0a0a` to `#855100`. Users who miss that color can treat the subtotal as complete. Null request costs already have a text fallback.

Add visible “Partially priced” or “Unpriced” text alongside the amount ([G14](https://www.w3.org/WAI/WCAG22/Techniques/general/G14)), following [RequestFacts.svelte:52–60](../../console/src/lib/features/usage/history/RequestFacts.svelte#L52-L60). Check both list layouts and the trace summary with colors suppressed and through the accessibility tree.

[RequestResultsList.svelte:191–195](../../console/src/lib/features/usage/history/RequestResultsList.svelte#L191-L195) ·
[RequestResultsList.svelte:323–325](../../console/src/lib/features/usage/history/RequestResultsList.svelte#L323-L325) ·
[RequestResultsList.svelte:379–383](../../console/src/lib/features/usage/history/RequestResultsList.svelte#L379-L383) ·
[TraceWaterfallPage.svelte:148–156](../../console/src/lib/features/usage/traces/TraceWaterfallPage.svelte#L148-L156) ·
[surfaces.css:292–294](../../console/src/styles/surfaces.css#L292-L294) ·
[history.go:218–220](../../internal/usage/reports/history.go#L218-L220) ·
[traces.go:250–253](../../internal/usage/reports/traces.go#L250-L253)

### D05 · Health indicates stale readings only by color

**[SC 1.4.1 Use of Color (A)](https://www.w3.org/TR/WCAG22/#use-of-color)**

On `/health`, compare Last progress and Worker checkpoint just above 20 seconds and Oldest pending event just above 35 seconds. In a Chromium fixture at 22, 21 and 36 seconds, the ages stayed readable, but only the warning color showed each had crossed the applicable threshold. The thresholds themselves are absent, so users cannot infer which readings need attention from the times alone.

Append “Stale” to affected values ([G14](https://www.w3.org/WAI/WCAG22/Techniques/general/G14)) and include the applicable threshold in help text. Verify the label appears at 21 seconds for progress and checkpoints or 36 seconds for pending events, clears at the boundary and stays absent for unknown ages.

[ReadinessPanels.svelte:47–57](../../console/src/lib/features/health/ReadinessPanels.svelte#L47-L57) ·
[ReadinessPanels.svelte:71–85](../../console/src/lib/features/health/ReadinessPanels.svelte#L71-L85) ·
[ReadinessPanels.svelte:130–135](../../console/src/lib/features/health/ReadinessPanels.svelte#L130-L135) ·
[ReadinessPanels.svelte:209–220](../../console/src/lib/features/health/ReadinessPanels.svelte#L209-L220) ·
[staleness.ts:1–3](../../console/src/lib/features/health/staleness.ts#L1-L3) ·
[staleness.ts:26–54](../../console/src/lib/features/health/staleness.ts#L26-L54)

### D06 · Overview loses the hourly count when the pointer moves toward it

**[SC 1.4.13 Content on Hover or Focus (AA)](https://www.w3.org/TR/WCAG22/#content-on-hover-or-focus)**

With traffic on Overview, hover a populated bar without clicking. Move straight to the reading above it. In Chromium, the hour and “4 requests” disappeared as the pointer left the bars because the range input lacked focus. Magnifier users cannot follow the pointer to read that content. This fails the [hoverable condition](https://www.w3.org/WAI/WCAG22/Understanding/content-on-hover-or-focus.html#hoverable).

Handle exit on one container encompassing plot, gap and readout ([SCR39](https://www.w3.org/WAI/WCAG22/Techniques/client-side-script/SCR39)). Keep the current value while the pointer crosses to the text. Verify this without clicking and retain keyboard navigation and Escape dismissal.

[OverviewTraffic.svelte:34–37](../../console/src/lib/features/overview/OverviewTraffic.svelte#L34-L37) ·
[OverviewTraffic.svelte:60–84](../../console/src/lib/features/overview/OverviewTraffic.svelte#L60-L84)

### D07 · Usage chart hover replaces instructions with no dismissal from elsewhere

**[SC 1.4.13 Content on Hover or Focus (AA)](https://www.w3.org/TR/WCAG22/#content-on-hover-or-focus)**

On `/usage`, focus Refresh, then hover a usage bucket. In Chromium the metrics and request link replaced the inspection instructions. Escape left them in place because the key handler is inside the chart. Escape worked after focusing the scrubber. On `/activity/tool-calls` with an hourly analytics fixture and focus on the Latency radio, the same renderer kept the metrics visible. A user cannot recover the instructions without moving the pointer or focus. The [dismissal exception](https://www.w3.org/WAI/WCAG22/Understanding/content-on-hover-or-focus.html#dismissible) excludes content that replaces meaningful instructions.

Keep the instructions visible in a separate area, or listen for Escape while the hover reading is open, without moving focus ([SCR39](https://www.w3.org/WAI/WCAG22/Techniques/client-side-script/SCR39)). Verify the original text is available with the pointer stationary and focus still outside the chart.

[UsageChart.svelte:265–271](../../console/src/lib/features/usage/reports/UsageChart.svelte#L265-L271) ·
[UsageChart.svelte:298–308](../../console/src/lib/features/usage/reports/UsageChart.svelte#L298-L308) ·
[UsageChart.svelte:387–397](../../console/src/lib/features/usage/reports/UsageChart.svelte#L387-L397) ·
[UsageChart.svelte:464–487](../../console/src/lib/features/usage/reports/UsageChart.svelte#L464-L487) ·
[UsageChart.svelte:505–524](../../console/src/lib/features/usage/reports/UsageChart.svelte#L505-L524) ·
[UsageReport.svelte:492–500](../../console/src/lib/features/usage/reports/UsageReport.svelte#L492-L500) ·
[ToolCallsAnalyticsPanel.svelte:158–167](../../console/src/lib/features/agents/activity/ToolCallsAnalyticsPanel.svelte#L158-L167)

### D08 · Pricing validation drops the identity of the invalid amount

**[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)**

On Price changes, enter a model and `-1` for **Input / million**, then create the revision. Chromium showed “Enter a non-negative decimal number.” No field was marked invalid. Users must search the entire form. The second explicit price of a rate-card fixture gave the same error and omitted the row number. The same generic error propagates from [container fees](../../console/src/lib/features/usage/pricing/priceEntry.ts#L257-L266), [tool fees](../../console/src/lib/features/usage/pricing/pricingValidation.ts#L31-L40), [tier rates](../../console/src/lib/features/usage/pricing/pricingValidation.ts#L74-L79) and [window multipliers](../../console/src/lib/features/usage/pricing/pricingValidation.ts#L129-L131).

Return the field key and applicable row indexes, name them in the error and pass it to the corresponding input ([G85](https://www.w3.org/WAI/WCAG22/Techniques/general/G85)). Verify a single invalid value in the second row leads users to that exact control with the correction attached.

[pricingValidation.ts:5–10](../../console/src/lib/features/usage/pricing/pricingValidation.ts#L5-L10) ·
[priceEntry.ts:226–243](../../console/src/lib/features/usage/pricing/priceEntry.ts#L226-L243) ·
[PriceFields.svelte:9–19](../../console/src/lib/features/usage/pricing/PriceFields.svelte#L9-L19) ·
[PricingRevisionForm.svelte:95–100](../../console/src/lib/features/usage/pricing/PricingRevisionForm.svelte#L95-L100) ·
[PricingRevisionsPanel.svelte:65–71](../../console/src/lib/features/usage/pricing/PricingRevisionsPanel.svelte#L65-L71) ·
[PricingRevisionsPanel.svelte:88–99](../../console/src/lib/features/usage/pricing/PricingRevisionsPanel.svelte#L88-L99) ·
[rateCardDraft.ts:48–51](../../console/src/lib/features/usage/pricing/rateCardDraft.ts#L48-L51) ·
[rateCardDraft.ts:68–73](../../console/src/lib/features/usage/pricing/rateCardDraft.ts#L68-L73) ·
[RateCardRevisionForm.svelte:77–107](../../console/src/lib/features/usage/pricing/RateCardRevisionForm.svelte#L77-L107)

### D09 · Calculator errors do not identify which count needs correction

**[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)** · **[SC 3.3.3 Error Suggestion (AA)](https://www.w3.org/TR/WCAG22/#error-suggestion)**

In **Cost calculator → Usage → More usage**, add two named tool calls, enter zero in the second Calls field and press Quote. Chromium reported “Tool calls must be a positive whole number” without identifying a row. Separately, several distinct token checks share “Token shares must fit inside the input and output totals.” For example, 10 inputs, 5 cached inputs, 2 audio inputs and 4 cached audio inputs triggered it. Increasing total inputs cannot correct the excess of cached audio over audio inputs.

Identify the tool and row or the offending pair of token fields. State which limit to satisfy and associate the error with the relevant input ([G177](https://www.w3.org/WAI/WCAG22/Techniques/general/G177)). Verify each failed rule names a correction that clears that error.

[calculatorUsage.ts:63–81](../../console/src/lib/features/usage/calculator/calculatorUsage.ts#L63-L81) ·
[calculatorUsage.ts:104–110](../../console/src/lib/features/usage/calculator/calculatorUsage.ts#L104-L110) ·
[CalculatorUsageFields.svelte:87–113](../../console/src/lib/features/usage/calculator/CalculatorUsageFields.svelte#L87-L113) ·
[CostCalculator.svelte:216–226](../../console/src/lib/features/usage/calculator/CostCalculator.svelte#L216-L226)

### D10 · Attribution filter errors omit known correction rules

**[SC 3.3.3 Error Suggestion (AA)](https://www.w3.org/TR/WCAG22/#error-suggestion)**

On Requests and Usage, expand More filters. Apply `bad key` or a 257-character value under a valid key. In Chromium both screens reported only that the entry was invalid. Users have to guess whether the character set, length or leading character caused rejection.

Explain the applicable rule next to the affected row ([G177](https://www.w3.org/WAI/WCAG22/Techniques/general/G177)). For example, suggest `bad_key` for the space and explain the 256-character value limit. Test invalid initials, embedded spaces, a 65-character key and an overlong value, each followed by a successful correction.

[AttributionFilterBuilder.svelte:71–87](../../console/src/lib/features/usage/AttributionFilterBuilder.svelte#L71-L87) ·
[attributionFilter.ts:8–10](../../console/src/lib/features/usage/attributionFilter.ts#L8-L10) ·
[attributionFilter.ts:72–83](../../console/src/lib/features/usage/attributionFilter.ts#L72-L83) ·
[RequestFilters.svelte:279–283](../../console/src/lib/features/usage/history/RequestFilters.svelte#L279-L283) ·
[requestListState.ts:145–150](../../console/src/lib/features/usage/history/requestListState.ts#L145-L150) ·
[UsageFilterForm.svelte:104–110](../../console/src/lib/features/usage/reports/UsageFilterForm.svelte#L104-L110) ·
[usageState.ts:131–136](../../console/src/lib/features/usage/reports/usageState.ts#L131-L136)

### D11 · Compare marks the prompt invalid for route and settings errors

**[SC 4.1.2 Name, Role, Value (A)](https://www.w3.org/TR/WCAG22/#name-role-value)** · **[SC 1.3.1 Info and Relationships (A)](https://www.w3.org/TR/WCAG22/#info-and-relationships)** · [W3C test for invalid fields](https://www.w3.org/WAI/WCAG22/Techniques/aria/ARIA21#tests)

In Playground Compare with a selected route, enter a valid message and Temperature `9`. Run the test. In Chromium only **Comparison prompt** acquired `aria-invalid="true"` and a description about temperature. The temperature field exposed neither. The same mapping applies to Top P, token limits, missing variables and missing routes. Assistive technology directs users to the wrong field.

Track the error target as well as the message, reveal collapsed settings and associate the correction with the failing input or route group. Verify a valid prompt stays valid for every settings error and is marked invalid for an empty message.

[compareState.svelte.ts:229–250](../../console/src/lib/features/playground/compareState.svelte.ts#L229-L250) ·
[compareState.svelte.ts:309–324](../../console/src/lib/features/playground/compareState.svelte.ts#L309-L324) ·
[PlaygroundCompareView.svelte:160–187](../../console/src/lib/features/playground/PlaygroundCompareView.svelte#L160-L187) ·
[PlaygroundCompareView.svelte:216–225](../../console/src/lib/features/playground/PlaygroundCompareView.svelte#L216-L225) ·
[PlaygroundCompareView.svelte:353–366](../../console/src/lib/features/playground/PlaygroundCompareView.svelte#L353-L366)

### D12 · Two-part telemetry credentials flag the first field regardless of which is missing

**[SC 4.1.2 Name, Role, Value (A)](https://www.w3.org/TR/WCAG22/#name-role-value)** · **[SC 1.3.1 Info and Relationships (A)](https://www.w3.org/TR/WCAG22/#info-and-relationships)** · [W3C test for invalid fields](https://www.w3.org/WAI/WCAG22/Techniques/aria/ARIA21#tests)

Create a telemetry export with Langfuse, enter a name and Public key, leave Secret key blank and submit. Chromium focused and marked only the populated Public key invalid. With Grafana Cloud the same test flagged Instance ID when API token was blank. Users relying on field errors can repeatedly edit the correct half of the pair.

Return the missing credential's key and attach the error to that input. If an error applies to the pair, name and describe a credential group. Verify each preset with either half absent and with both omitted where existing credentials may be kept.

[presets.ts:34–45](../../console/src/lib/features/exports/presets.ts#L34-L45) ·
[presets.ts:94–99](../../console/src/lib/features/exports/presets.ts#L94-L99) ·
[presets.ts:162–166](../../console/src/lib/features/exports/presets.ts#L162-L166) ·
[exportSinkDraft.ts:84–95](../../console/src/lib/features/exports/exportSinkDraft.ts#L84-L95) ·
[ExportSinkDialog.svelte:156–162](../../console/src/lib/features/exports/ExportSinkDialog.svelte#L156-L162) ·
[ExportSinkDialog.svelte:314–325](../../console/src/lib/features/exports/ExportSinkDialog.svelte#L314-L325)

### D13 · Several forms hide prerequisites until submission or leave the action disabled

**[SC 3.3.2 Labels or Instructions (A)](https://www.w3.org/TR/WCAG22/#labels-or-instructions)** · [W3C guidance on identifying required fields](https://www.w3.org/WAI/WCAG22/Understanding/labels-or-instructions.html)

- In Playground **Advanced → Audio translation** with a translation-capable route fixture, Run test remains disabled until a route, inference API key and file are supplied. The composer computes a reason but disables submission and the shortcut without showing it. “Blank fields use provider defaults” compounds the ambiguity. Chromium enabled the action after all three were supplied and disabled it again when the key was cleared. See [playgroundPlan.ts:118–133](../../console/src/lib/features/playground/playgroundPlan.ts#L118-L133), [PlaygroundComposer.svelte:361–365](../../console/src/lib/features/playground/PlaygroundComposer.svelte#L361-L365), [PlaygroundComposer.svelte:422–436](../../console/src/lib/features/playground/PlaygroundComposer.svelte#L422-L436), [PlaygroundComposer.svelte:530–565](../../console/src/lib/features/playground/PlaygroundComposer.svelte#L530-L565), [PublicKeyField.svelte:12](../../console/src/lib/features/playground/PublicKeyField.svelte#L12) and [PlaygroundComposer.svelte:1227–1233](../../console/src/lib/features/playground/PlaygroundComposer.svelte#L1227-L1233).
- On a **new Stripe meter export**, the dialog explains the required marker, yet Restricted API key has none. Chromium exposed it as optional and rejected a blank key on submission. See [ExportSinkDialog.svelte:186–197](../../console/src/lib/features/exports/ExportSinkDialog.svelte#L186-L197), [ExportSinkDialog.svelte:305–313](../../console/src/lib/features/exports/ExportSinkDialog.svelte#L305-L313) and [sinkSettings.ts:181–190](../../console/src/lib/features/exports/sinkSettings.ts#L181-L190).
- In a **new capture policy** with a sink selected, clear Input and Output so no Include checkbox remains selected. Chromium disabled Create capture policy with no explanation. No marker or hint identified the required group. See [CapturePolicyDialog.svelte:193–205](../../console/src/lib/features/exports/CapturePolicyDialog.svelte#L193-L205), [CapturePolicyDialog.svelte:312–319](../../console/src/lib/features/exports/CapturePolicyDialog.svelte#L312-L319) and [capturePolicyDraft.ts:54–61](../../console/src/lib/features/exports/capturePolicyDraft.ts#L54-L61).
- On **Price changes**, the required markers omit the need for a qualifying price. Enter a model and just a Batch multiplier. Submitting produces “Enter at least one price.” See [PricingRevisionForm.svelte:46–49](../../console/src/lib/features/usage/pricing/PricingRevisionForm.svelte#L46-L49), [PricingRevisionForm.svelte:95–99](../../console/src/lib/features/usage/pricing/PricingRevisionForm.svelte#L95-L99) and [pricingRevisionDraft.ts:35–61](../../console/src/lib/features/usage/pricing/pricingRevisionDraft.ts#L35-L61).

Users who need explicit instructions have to infer what to enter. Mark individual requirements visibly and programmatically. Use a group legend such as “Include (choose at least one)” and explain the qualifying price group before its fields ([H90](https://www.w3.org/WAI/WCAG22/Techniques/html/H90)). Display the current reason whenever Run test is blocked. Verify users can identify each requirement before submitting, including when switching modes or editing a stored credential.

### D16 · Expanded forms, prose and usage facts inherit the full table width

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)** · [W3C guidance on individual cells](https://www.w3.org/WAI/WCAG22/Understanding/reflow.html)

At 320 CSS px in Chromium, scroll to the row action and expand each detail. The [two-dimensional layout exception](https://www.w3.org/TR/WCAG22/#reflow) covers the grid relationships. These individual cells contain material that can stack. Zoomed users must pan back and forth inside the table as they read or edit.

- **Usage → Show details** produced a 1,380 px definition list with telemetry and feedback columns inside a 286 px viewport. Most metrics were offscreen. See [UsageReport.svelte:753–762](../../console/src/lib/features/usage/reports/UsageReport.svelte#L753-L762) and [UsageReport.svelte:1013–1025](../../console/src/lib/features/usage/reports/UsageReport.svelte#L1013-L1025).
- **Rate cards → Publish revision** with two explicit prices in a fixture produced a 644 px form in the same space. The first Model input extended to x=675 while the table ended at x=304. See [RateCardsPanel.svelte:204–217](../../console/src/lib/features/usage/pricing/RateCardsPanel.svelte#L204-L217), [RateCardRevisionForm.svelte:56–79](../../console/src/lib/features/usage/pricing/RateCardRevisionForm.svelte#L56-L79) and [RateCardRevisionForm.svelte:95–107](../../console/src/lib/features/usage/pricing/RateCardRevisionForm.svelte#L95-L107).
- **Telemetry exports → Gaps** and **Delivery lookup** in a CloudEvents fixture rendered the empty-state prose and form inside a 792 px cell. At the action’s scroll position, the 764 px lookup form began at x=−473 and the entire Look up button was offscreen to the left. See [ExportSinksPanel.svelte:300–311](../../console/src/lib/features/exports/ExportSinksPanel.svelte#L300-L311), [ExportSinkHistory.svelte:27–47](../../console/src/lib/features/exports/ExportSinkHistory.svelte#L27-L47) and [MeteringDeliveryLookup.svelte:36–53](../../console/src/lib/features/exports/MeteringDeliveryLookup.svelte#L36-L53).

Render expanded material in an adjacent panel outside the horizontal scroller, or constrain and position the detail wrapper within the visible table container ([G225](https://www.w3.org/WAI/WCAG22/Techniques/general/G225)). Verify at 320 px that every sentence, fact and form action can be read and operated by scrolling vertically after expansion, including from a rightmost trigger.

[tables.css:1–24](../../console/src/styles/tables.css#L1-L24)

### D17 · Hourly chart timestamps overlap when text spacing increases

**[SC 1.4.12 Text Spacing (AA)](https://www.w3.org/TR/WCAG22/#text-spacing)**

In a two-bucket hourly fixture at 540 CSS px in Chromium, the first timestamp ended at x=257 and the last started at x=308. With 1.5 line height, 2 em paragraph spacing, 0.12 em letter spacing and 0.16 em word spacing, those edges moved to 307 and 258. The labels overprinted one another by 49 px. At 320 px they overlapped even at default spacing. In the hourly Latency chart on `/activity/tool-calls`, spacing changes at 540 px caused a 65 px overlap. See [ToolCallsAnalyticsPanel.svelte:158–167](../../console/src/lib/features/agents/activity/ToolCallsAnalyticsPanel.svelte#L158-L167). Users cannot read the plotted interval directly, though View chart data offers the individual timestamps.

![Previous audit screenshot of overlapping hourly timestamps beneath a two-point usage chart with increased text spacing.](../images/accessibility-usage-axis.png)

Measure the rendered label widths and move endpoints to separate lines or use a shorter visible time format with the full date and timezone alongside ([F104](https://www.w3.org/WAI/WCAG22/Techniques/failures/F104)). Verify both day and hour ranges with the spacing override at 540 and 320 px.

[UsageChart.svelte:167–181](../../console/src/lib/features/usage/reports/UsageChart.svelte#L167-L181) ·
[UsageChart.svelte:454–461](../../console/src/lib/features/usage/reports/UsageChart.svelte#L454-L461) ·
[UsageChart.svelte:652–663](../../console/src/lib/features/usage/reports/UsageChart.svelte#L652-L663)

### D18 · Billing reconciliation mixes provider headers in one row group

**[SC 1.3.1 Info and Relationships (A)](https://www.w3.org/TR/WCAG22/#info-and-relationships)** · [W3C row grouping guidance](https://www.w3.org/WAI/tutorials/tables/irregular/)

Open Billing reconciliation with two providers covering the same day. In Chromium with a fixture, both provider headings used `scope="rowgroup"` inside one `tbody`. The accessibility tree exposed a single body group containing both headings, both daily amounts and both Totals rows. The markup does not establish where the first provider's scope ends. Users navigating amounts by cell can attribute charges to the wrong provider.

Render a separate `tbody` per provider with a scoped provider header, or associate provider, day and column headers explicitly ([H43](https://www.w3.org/WAI/WCAG22/Techniques/html/H43)). Verify each daily amount and total has only its own provider in table navigation.

[ReconciliationPanel.svelte:67–90](../../console/src/lib/features/usage/reconciliation/ReconciliationPanel.svelte#L67-L90) ·
[ReconciliationPanel.svelte:142–180](../../console/src/lib/features/usage/reconciliation/ReconciliationPanel.svelte#L142-L180) ·
[QueryTable.svelte:163–168](../../console/src/lib/components/QueryTable.svelte#L163-L168)

### D19 · Requests exposes a failed session summary as an ordinary note

**[SC 4.1.3 Status Messages (AA)](https://www.w3.org/TR/WCAG22/#status-messages)**

In Requests, enter a Session ID and select Apply. With the session summary endpoint returning 503, Chromium kept focus on Apply and exposed “0 requests on this page” as a live count. The separate failure appeared only as a note. Someone listening for results can miss that the session totals are unavailable.

Mark the warning as a live error using the existing Callout property ([ARIA19](https://www.w3.org/WAI/WCAG22/Techniques/aria/ARIA19)). Recheck a delayed failure and retry with focus on Apply. Announce the failure once, independently of the page count.

[RequestResultsList.svelte:224–233](../../console/src/lib/features/usage/history/RequestResultsList.svelte#L224-L233) ·
[SessionTimeline.svelte:55–60](../../console/src/lib/features/usage/history/SessionTimeline.svelte#L55-L60) ·
[SessionTimeline.svelte:78–84](../../console/src/lib/features/usage/history/SessionTimeline.svelte#L78-L84) ·
[Callout.svelte:18–32](../../console/src/lib/components/Callout.svelte#L18-L32)

The Playground part of the previous finding is resolved. The [replay banners](../../console/src/lib/features/playground/PlaygroundPage.svelte#L115-L134) now request polite loading and success announcements and an assertive error. A 404 replay fixture exposed an alert in Chromium.

### D20 · Routing savings filters return empty reports silently

**[SC 4.1.3 Status Messages (AA)](https://www.w3.org/TR/WCAG22/#status-messages)**

On Routing savings, change an interval with results to one with none and select **Apply filters**. In Chromium with both reports stubbed, focus stayed on Apply filters. “No routing comparisons in this interval” and “No shadow comparisons in this interval” appeared as headings. Neither live region contained the outcome. Users listening for completion can mistake an empty report for a pending one.

Add a persistent polite status summarizing both authorized reports once their current queries settle ([ARIA22](https://www.w3.org/WAI/WCAG22/Techniques/aria/ARIA22)). Verify the empty, mixed and nonempty cases, without announcing previous rows during loading. Leave the result tables out of the live region.

[RoutingReportsPage.svelte:41–63](../../console/src/lib/features/usage/reports/RoutingReportsPage.svelte#L41-L63) ·
[RoutingReportsPage.svelte:94–109](../../console/src/lib/features/usage/reports/RoutingReportsPage.svelte#L94-L109) ·
[RoutingReportsPage.svelte:142–156](../../console/src/lib/features/usage/reports/RoutingReportsPage.svelte#L142-L156) ·
[QueryTable.svelte:120–138](../../console/src/lib/components/QueryTable.svelte#L120-L138) ·
[EmptyState.svelte:7–11](../../console/src/lib/components/EmptyState.svelte#L7-L11)

### D21 · Overview refresh completion is only visible in a timestamp

**[SC 4.1.3 Status Messages (AA)](https://www.w3.org/TR/WCAG22/#status-messages)**

Activate Refresh on a populated desktop Overview. In Chromium the timestamp advanced while focus remained on the button. Its busy state cleared, but the visible “Updated” text was an ordinary span. A user listening for the updated time has to navigate away from the button to check it.

Use a [persistent status (ARIA22)](https://www.w3.org/WAI/WCAG22/Techniques/aria/ARIA22) for manual refresh completion, populated with the updated time once the relevant panels settle. Preserve individual failure messages. Verify a successful refresh announces the new time once and a failed panel cannot trigger a misleading all-clear.

[Overview.svelte:80–103](../../console/src/lib/features/overview/Overview.svelte#L80-L103)

### D23 · Rated request links omit their visible counts

**[SC 2.5.3 Label in Name (A)](https://www.w3.org/TR/WCAG22/#label-in-name)**

On `/usage`, break down by route as a user with request access. With three rated requests for `browser-route`, Chromium showed a link labeled “3” under Rated requests. The link and cell names were both “View rated requests for browser-route”. A voice user trying to follow “3” has no matching link name. The plain count is available when the user lacks permission to open requests.

Keep the formatted number as the first part of the link name and append visually hidden context such as “rated requests for browser-route” ([G208](https://www.w3.org/WAI/WCAG22/Techniques/general/G208)). Verify both single-digit and abbreviated counts match the visible text exactly and open the correct filtered requests.

[UsageReport.svelte:609–614](../../console/src/lib/features/usage/reports/UsageReport.svelte#L609-L614) ·
[UsageReport.svelte:710–727](../../console/src/lib/features/usage/reports/UsageReport.svelte#L710-L727)

### D24 · Canceling saved view deletion restarts keyboard navigation

**[SC 2.4.3 Focus Order (A)](https://www.w3.org/TR/WCAG22/#focus-order)**

On `/usage` and `/requests`, expand Saved views, select an editable view, press Enter on Delete view and dismiss with Escape. In Chromium the confirmation focused Cancel, then focus fell to the document body and Tab returned to Skip to main content. The form disables the delete trigger during confirmation, leaving it unavailable when the dialog tries to restore focus. Keyboard users must traverse the shell to return to the still-selected view.

Keep the trigger focusable behind the modal and retain the existing duplicate-activation guard, or explicitly restore focus once it is enabled ([H102](https://www.w3.org/WAI/WCAG22/Techniques/html/H102)). Verify Escape and Cancel return to Delete view, Tab continues to View name, and confirmed deletion moves to the saved-view selector or another nearby available action. Retain the deletion safeguards in D01.

[UsagePage.svelte:206–212](../../console/src/lib/features/usage/reports/UsagePage.svelte#L206-L212) ·
[RequestsPage.svelte:65–72](../../console/src/lib/features/usage/history/RequestsPage.svelte#L65-L72) ·
[SavedFilters.svelte:130–145](../../console/src/lib/features/usage/SavedFilters.svelte#L130-L145) ·
[SavedFilters.svelte:188–199](../../console/src/lib/features/usage/SavedFilters.svelte#L188-L199) ·
[Button.svelte:51–58](../../console/src/lib/components/Button.svelte#L51-L58) ·
[Dialog.svelte:48–58](../../console/src/lib/components/Dialog.svelte#L48-L58)

### D25 · Stripe mapping errors omit the affected row

**[SC 1.3.1 Info and Relationships (A)](https://www.w3.org/TR/WCAG22/#info-and-relationships)** · **[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)**

In a new Stripe meter export, supply the name and a test key, leave the first mapping empty, add a second mapping and choose a project only in the second. Submit. Chromium focused “Every customer mapping needs a customer ID.” Only the second row is incomplete under the validation rule. Neither customer input was marked invalid. Both Project / Stripe customer / Remove mapping sets appeared in one group, although the grid pairs them visually. A user can fill or remove the wrong mapping.

Give each mapping a numbered fieldset legend and include that number in Remove mapping ([H71](https://www.w3.org/WAI/WCAG22/Techniques/html/H71)). Preserve the original row index through validation, name the missing field in the message and associate it with that control ([G83](https://www.w3.org/WAI/WCAG22/Techniques/general/G83)). Verify a blank row remains optional, each half-filled row directs users to its missing field, and removing an earlier row updates the associations.

[ExportSinkDialog.svelte:388–394](../../console/src/lib/features/exports/ExportSinkDialog.svelte#L388-L394) ·
[StripeMeterFields.svelte:41–65](../../console/src/lib/features/exports/StripeMeterFields.svelte#L41-L65) ·
[StripeMeterFields.svelte:83–88](../../console/src/lib/features/exports/StripeMeterFields.svelte#L83-L88) ·
[sinkSettings.ts:181–191](../../console/src/lib/features/exports/sinkSettings.ts#L181-L191) ·
[exportSinkDraft.ts:76–83](../../console/src/lib/features/exports/exportSinkDraft.ts#L76-L83)

### D26 · Export stream limits disagree with the form

**[SC 2.4.6 Headings and Labels (AA)](https://www.w3.org/TR/WCAG22/#headings-and-labels)** · **[SC 3.3.2 Labels or Instructions (A)](https://www.w3.org/TR/WCAG22/#labels-or-instructions)**

- **Signed usage records → New export.** Keep Installation selected and enter a name and destination. The legend says “Record streams (up to 4)”. Clear all six options and save. Chromium reported “Choose between one and 6 streams.” Selecting all six produced an intercepted submission with six distinct streams, which the server’s stream rule permits at installation scope. A user following the legend may omit two needed streams. See [glossary.ts:160–163](../../console/src/lib/copy/glossary.ts#L160-L163), [SinkEditor.svelte:65–69](../../console/src/lib/features/exports/signed/SinkEditor.svelte#L65-L69), [SinkEditor.svelte:85–97](../../console/src/lib/features/exports/signed/SinkEditor.svelte#L85-L97), [sinkDraft.ts:54–58](../../console/src/lib/features/exports/signed/sinkDraft.ts#L54-L58) and [validation.go:40–55](../../internal/export/sinks/validation.go#L40-L55).
- **Telemetry exports → New telemetry export.** Choose Custom, HTTPS and JSON and supply a name and destination. Clearing Requests disabled Create sink without a requirement on the Streams legend. Checking all eight enabled the action and sent eight values in the intercepted request. The server allows only one to six. Users get no advance notice of either limit. See [ExportSinkDialog.svelte:255–276](../../console/src/lib/features/exports/ExportSinkDialog.svelte#L255-L276), [ExportSinkDialog.svelte:394–400](../../console/src/lib/features/exports/ExportSinkDialog.svelte#L394-L400), [exportSinkDraft.ts:76–83](../../console/src/lib/features/exports/exportSinkDraft.ts#L76-L83), [exportSinkDraft.ts:109–119](../../console/src/lib/features/exports/exportSinkDraft.ts#L109-L119) and [spec.go:87–103](../../internal/export/destination/spec.go#L87-L103).

Put the actual selection range in each legend ([H90](https://www.w3.org/WAI/WCAG22/Techniques/html/H90)). Derive it from the scope and format rules, retaining locked single-stream instructions. Check the range before submission and show the correction beside the group. Verify zero, one, four, five and six selections, a seventh telemetry choice and project scope with Audit unavailable.

### D27 · Overview pins an hour on touch down

**[SC 2.5.2 Pointer Cancellation (A)](https://www.w3.org/TR/WCAG22/#pointer-cancellation)** · [W3C down-event test F101](https://www.w3.org/WAI/WCAG22/Techniques/failures/F101)

On a populated Overview chart, start with no hour selected. In Chromium touch emulation, touching the 04:00 bar moved focus to Inspect hourly requests and selected that hour before release. Lifting the finger left it selected. Moving below the plot before releasing or canceling the touch also left the changed selection. A stray touch while scrolling can move focus and replace the user's reading.

The press completes the selection. There is no release step to abort or reverse it, and selecting an hour does not require immediate activation. Escape clears the reading afterwards. On the Usage chart, an ordinary tap starting outside chart focus cleared the preview on release, so that case is excluded.

Commit selection and focus on a click released inside the plot. Keep hover and drag previews separate from the committed hour and restore the previous value on cancellation ([W3C guidance on release and reversal](https://www.w3.org/WAI/WCAG22/Understanding/pointer-cancellation.html)). Check touch and mouse with an existing selection and with none. Releasing outside or starting a scroll must leave focus and the previous reading intact.

[OverviewTraffic.svelte:34–50](../../console/src/lib/features/overview/OverviewTraffic.svelte#L34-L50) ·
[OverviewTraffic.svelte:72–84](../../console/src/lib/features/overview/OverviewTraffic.svelte#L72-L84) ·
[OverviewTraffic.svelte:93–104](../../console/src/lib/features/overview/OverviewTraffic.svelte#L93-L104) ·
[UsageChart.svelte:284–296](../../console/src/lib/features/usage/reports/UsageChart.svelte#L284-L296) ·
[UsageChart.svelte:387–397](../../console/src/lib/features/usage/reports/UsageChart.svelte#L387-L397)

### D28 · Repeated price and tool fields lose their row context

**[SC 1.3.1 Info and Relationships (A)](https://www.w3.org/TR/WCAG22/#info-and-relationships)**

Under Price changes, add two tool fees and two container tiers. The grid places each fee beside its tool or tier. Chromium exposed repeated “Fee” and “Fee per session” inputs with only the overall section group. Removing a fee has row context, but the fee inputs do not. In Time windows the days have numbered groups, while Start, End and Multiplier sit outside them. The same editor serves explicit rate-card prices.

On Price lists, open Snapshots → Publish and add two overrides. Chromium showed numbered Remove actions, but each visually bordered set of Model and Unit price inputs lacked a corresponding group in the accessibility tree. See [PricingSourceSnapshots.svelte:259–280](../../console/src/lib/features/usage/pricing/PricingSourceSnapshots.svelte#L259-L280), [PricingSourceSnapshots.svelte:288–321](../../console/src/lib/features/usage/pricing/PricingSourceSnapshots.svelte#L288-L321) and [PricingSourceSnapshots.svelte:512–525](../../console/src/lib/features/usage/pricing/PricingSourceSnapshots.svelte#L512-L525).

In Cost calculator → Usage → More usage, add two tool calls. Each Calls input and each Remove tool call button has the same name with no row grouping. Users navigating between controls can alter a different tool’s count or price.

Wrap each visual row in a named group or fieldset with a legend identifying its position and, where available, its tool or tier ([H71](https://www.w3.org/WAI/WCAG22/Techniques/html/H71)). Include the row context in calculator removal actions. Verify each fee, time, count and removal action can be tied to its row before and after deleting the preceding row.

[PriceFields.svelte:9–19](../../console/src/lib/features/usage/pricing/PriceFields.svelte#L9-L19) ·
[RateCardRevisionForm.svelte:77–107](../../console/src/lib/features/usage/pricing/RateCardRevisionForm.svelte#L77-L107) ·
[PriceExtraFields.svelte:56–71](../../console/src/lib/features/usage/pricing/PriceExtraFields.svelte#L56-L71) ·
[PriceExtraFields.svelte:84–98](../../console/src/lib/features/usage/pricing/PriceExtraFields.svelte#L84-L98) ·
[PriceExtraFields.svelte:111–135](../../console/src/lib/features/usage/pricing/PriceExtraFields.svelte#L111-L135) ·
[PriceExtraFields.svelte:154–184](../../console/src/lib/features/usage/pricing/PriceExtraFields.svelte#L154-L184) ·
[PriceExtraFields.svelte:208–217](../../console/src/lib/features/usage/pricing/PriceExtraFields.svelte#L208-L217) ·
[CalculatorUsageFields.svelte:93–107](../../console/src/lib/features/usage/calculator/CalculatorUsageFields.svelte#L93-L107) ·
[CalculatorUsageFields.svelte:120–125](../../console/src/lib/features/usage/calculator/CalculatorUsageFields.svelte#L120-L125)

### D30 · Empty batch previews are silent

**[SC 4.1.3 Status Messages (AA)](https://www.w3.org/TR/WCAG22/#status-messages)**

On a batch detail page with both files available, switch from a populated Output stream to an empty Error stream. With a delayed preview fixture, Chromium retained focus on Error stream and exposed its pressed state. “Stream is empty” appeared only as a heading. Reload preview produced the same result with focus on Reload preview. Someone relying on spoken updates can miss that the file returned no entries.

Pass a short, stream-specific `resultStatus` to QueryTable, which already provides a polite status region and suppresses stale results during a fetch ([ARIA22](https://www.w3.org/WAI/WCAG22/Techniques/aria/ARIA22)). Verify switching and reloading announce the current empty outcome once. Test a populated file and a failed fetch separately. Keep excerpts out of the announcement.

[BatchJobDetail.svelte:90–100](../../console/src/lib/features/batches/BatchJobDetail.svelte#L90-L100) ·
[BatchJobDetail.svelte:321–342](../../console/src/lib/features/batches/BatchJobDetail.svelte#L321-L342) ·
[BatchJobDetail.svelte:357–367](../../console/src/lib/features/batches/BatchJobDetail.svelte#L357-L367) ·
[QueryTable.svelte:120–138](../../console/src/lib/components/QueryTable.svelte#L120-L138) ·
[QueryTable.svelte:185–205](../../console/src/lib/components/QueryTable.svelte#L185-L205) ·
[actions.go:460–480](../../internal/resources/batches/admin/actions.go#L460-L480)

### D31 · Batch preview excerpts require panning within one cell

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)** · [W3C guidance on individual cells](https://www.w3.org/WAI/WCAG22/Understanding/reflow.html)

At 320 CSS px, preview a completed batch with an ordinary JSONL response containing several sentences. In Chromium a 248-byte fixture produced a 330 px Excerpt cell with wrapped lines up to 296 px wide. The 281 px scroller reserved 144 px for the sticky Line column, leaving about 137 px to read each line. At the far right, hit testing over the beginning of a line returned the pinned line number. Users must pan back and forth even to read one excerpt. The table needs column alignment, but the text within this cell can wrap further without losing meaning.

On narrow screens, move the excerpt below the row or bound its wrapping width to the visible area remaining beside the sticky column. Verify the full text of a 280-byte preview can be read by scrolling vertically once the excerpt is in view. Repeat with a long error message and a redaction badge.

[BatchJobDetail.svelte:357–370](../../console/src/lib/features/batches/BatchJobDetail.svelte#L357-L370) ·
[BatchJobDetail.svelte:383–390](../../console/src/lib/features/batches/BatchJobDetail.svelte#L383-L390) ·
[BatchJobDetail.svelte:526–530](../../console/src/lib/features/batches/BatchJobDetail.svelte#L526-L530) ·
[tables.css:95–115](../../console/src/styles/tables.css#L95-L115) ·
[actions.go:34–38](../../internal/resources/batches/admin/actions.go#L34-L38) ·
[actions.go:576–592](../../internal/resources/batches/admin/actions.go#L576-L592)

## Other observed risks

### D15 · The model suffix field boundary blends into the wildcard panel

**[SC 1.4.11 Non-text Contrast (AA)](https://www.w3.org/TR/WCAG22/#non-text-contrast)**

Select a wildcard route such as `team/chat/*` in Playground. In Chromium with a wildcard fixture, the editable suffix had no border of its own. The composite field's border against its panel measured 1.27:1 in light mode (`#dedede` on `#f8f8f8`) and 1.37:1 in dark mode (`#353535` on `#1d1d1d`). The prefix separator uses the same weak color. Low-vision users can miss where fixed text ends and editing begins. The visible label and placeholder may suffice to identify the input. Treat this as a risk where the boundary is needed, as explained in the [W3C guidance on control boundaries](https://www.w3.org/WAI/WCAG22/Understanding/non-text-contrast.html).

Use `--border-field` on the outer boundary and prefix divider. Against the panel this gives 3.47:1 in light mode and 3.31:1 in dark mode. Preserve the new `--focus` outline. Verify at least 3:1 against adjacent surfaces in both themes with a filled suffix.

[PlaygroundComposer.svelte:461–480](../../console/src/lib/features/playground/PlaygroundComposer.svelte#L461-L480) ·
[PlaygroundComposer.svelte:1302–1309](../../console/src/lib/features/playground/PlaygroundComposer.svelte#L1302-L1309) ·
[PlaygroundComposer.svelte:1330–1367](../../console/src/lib/features/playground/PlaygroundComposer.svelte#L1330-L1367) ·
[tokens.css:10–23](../../console/src/styles/tokens.css#L10-L23)

### D22 · Batch inspection tabs need panning with increased spacing

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)** · **[SC 1.4.12 Text Spacing (AA)](https://www.w3.org/TR/WCAG22/#text-spacing)**

At 320 CSS px the inspection tabs fit at default spacing in Chromium, WebKit and Firefox. With the text spacing override in Chromium the tab strip grew to 327 px and the document to 360 px. In Firefox and WebKit the strip measured 328 px and the document 361 px. Since scrolling still exposed the labels, this combined test alone does not establish text loss.

Allow wrapping or stack the tabs ([C36](https://www.w3.org/WAI/WCAG22/Techniques/css/C36)), then verify all three remain visible and arrow-key navigation still works.

[BatchJobDetail.svelte:44–49](../../console/src/lib/features/batches/BatchJobDetail.svelte#L44-L49) ·
[BatchJobDetail.svelte:299–315](../../console/src/lib/features/batches/BatchJobDetail.svelte#L299-L315) ·
[BatchJobDetail.svelte:494–514](../../console/src/lib/features/batches/BatchJobDetail.svelte#L494-L514)

### D29 · Cleared feedback fields become zero

**[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)** · **[SC 3.3.2 Labels or Instructions (A)](https://www.w3.org/TR/WCAG22/#labels-or-instructions)**

On a request detail page open Score. Clear both prefilled inputs and choose Save score. Chromium sent `value: 0` and `weight: 0` in the intercepted request. Conversion runs before validation. The server requires a score and defaults an omitted weight to 1. A user clearing a field can unintentionally record a zero or suppress the score's weight. The interface gives the ranges but no blank-value behavior.

This is conditional because the console accepts blank strings as zero and detects no input error. Verify the intended meaning of blank separately from explicit zero. If blank means missing, mark Score required, identify an empty score before conversion and state the default for an omitted weight ([G83](https://www.w3.org/WAI/WCAG22/Techniques/general/G83)). If blank means zero, explain that beside both inputs. Test blank, spaces, explicit zero and both range endpoints against the outgoing body.

[RequestDetailActions.svelte:81–97](../../console/src/lib/features/usage/history/RequestDetailActions.svelte#L81-L97) ·
[RequestDetailActions.svelte:149–171](../../console/src/lib/features/usage/history/RequestDetailActions.svelte#L149-L171) ·
[feedback.go:21–25](../../internal/usage/reports/feedback.go#L21-L25) ·
[feedback.go:61–74](../../internal/usage/reports/feedback.go#L61-L74)

## Resolved since the previous audit

| ID | WCAG 2.2 | Evidence and regression check |
| --- | --- | --- |
| D01 | [3.3.4 Error Prevention (Legal, Financial, Data) (AA)](https://www.w3.org/TR/WCAG22/#error-prevention-legal-financial-data) | On Usage and Requests, Enter now opens a named, scope-specific confirmation with Cancel focused. Escape sent no DELETE. Confirming the installation fixture sent one intercepted DELETE for the selected view. Repeat with project and personal views. See [SavedFilters.svelte:120–145](../../console/src/lib/features/usage/SavedFilters.svelte#L120-L145) and [ConfirmDialog.svelte:26–45](../../console/src/lib/components/ConfirmDialog.svelte#L26-L45). |
| D02 | [2.1.1 Keyboard (A)](https://www.w3.org/TR/WCAG22/#keyboard) | In WebKit 27.2, Firefox 162 and Chromium 161, Tab from Copy JSON reached the named Raw JSON region. Page Down scrolled the 929 px fixture inside its 382 px viewport. Check each structured block and reverse Tab too. See [RequestCapturedPayload.svelte:180–185](../../console/src/lib/features/usage/history/RequestCapturedPayload.svelte#L180-L185), [RequestCapturedPayload.svelte:208–212](../../console/src/lib/features/usage/history/RequestCapturedPayload.svelte#L208-L212), [RequestCapturedPayload.svelte:218–245](../../console/src/lib/features/usage/history/RequestCapturedPayload.svelte#L218-L245) and [CodeBlock.svelte:21–28](../../console/src/lib/components/CodeBlock.svelte#L21-L28). |
| D14 | [4.1.2 Name, Role, Value (A)](https://www.w3.org/TR/WCAG22/#name-role-value) | In Playground → Tools → Inline JSON, Enter on Add tool exposed expanded state and a reference to the editor. Cancel restored focus to the collapsed button in Chromium. Repeat after saving a tool. See [PlaygroundComposer.svelte:932–944](../../console/src/lib/features/playground/PlaygroundComposer.svelte#L932-L944) and [PlaygroundComposer.svelte:971–980](../../console/src/lib/features/playground/PlaygroundComposer.svelte#L971-L980). |
