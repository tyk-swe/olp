# Usage, pricing, requests, Playground, jobs and exports

[Audit scope, priorities and coverage](accessibility.md)

## Level A and AA findings

### D01 · A single activation permanently deletes a saved view

**[SC 3.3.4 Error Prevention (Legal, Financial, Data) (AA)](https://www.w3.org/TR/WCAG22/#error-prevention-legal-financial-data)**

In Saved views on `/usage` and `/requests`, choose an editable view and press Enter on **Delete view**. In Chromium, with the list and delete responses intercepted, the first activation sent DELETE on both pages. The server deletes the record and the success notice offers no recovery. An unintended keypress can erase a shared filter for everyone. The ETag checks for concurrent edits, leaving accidental deletion unguarded.

Confirm the name and sharing scope before deletion, defaulting to Cancel, or support undo. Verify that cancellation preserves the record and sends no DELETE, and that only the confirmed view is removed.

[UsagePage.svelte:176–182](../../console/src/lib/features/usage/reports/UsagePage.svelte#L176-L182) ·
[RequestsPage.svelte:65–72](../../console/src/lib/features/usage/history/RequestsPage.svelte#L65-L72) ·
[SavedFilters.svelte:144–151](../../console/src/lib/features/usage/SavedFilters.svelte#L144-L151) ·
[SavedFilters.svelte:87–102](../../console/src/lib/features/usage/SavedFilters.svelte#L87-L102) ·
[savedFilters.ts:26–31](../../console/src/lib/features/usage/savedFilters.ts#L26-L31) ·
[savedviews.go:498](../../internal/usage/savedviews/savedviews.go#L498)

### D02 · Keyboard users cannot scroll long captured payloads in WebKit

**[SC 2.1.1 Keyboard (A)](https://www.w3.org/TR/WCAG22/#keyboard)**

On a request detail page, load a captured payload and tab from **Copy JSON** through Structured and Raw JSON. With a long synthetic payload, WebKit 27.2 skipped every scrollable `pre`. The 6,097 px raw result had a 382 px viewport and stayed at scroll position zero after Page Down. Message, output and tool sections also skipped directly to the next control. Chromium and Firefox made the overflowing boxes focusable automatically.

Use [CodeBlock.svelte:21–28](../../console/src/lib/components/CodeBlock.svelte#L21-L28) for the raw body, each message, fallback input, output and tool calls. Give each region a distinct name. Verify that Tab reaches every long block, Page Down exposes its last line and Tab exits in both directions.

[RequestCapturedPayload.svelte:182–184](../../console/src/lib/features/usage/history/RequestCapturedPayload.svelte#L182-L184) ·
[RequestCapturedPayload.svelte:201–218](../../console/src/lib/features/usage/history/RequestCapturedPayload.svelte#L201-L218) ·
[RequestCapturedPayload.svelte:222–239](../../console/src/lib/features/usage/history/RequestCapturedPayload.svelte#L222-L239) ·
[RequestCapturedPayload.svelte:317–324](../../console/src/lib/features/usage/history/RequestCapturedPayload.svelte#L317-L324)

### D03 · Deep trace rows lose their labels and overlap controls

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)** · **[SC 2.5.8 Target Size (Minimum) (AA)](https://www.w3.org/TR/WCAG22/#target-size-minimum)**

At 320 CSS px in Chromium, open a trace with 14 nested spans. Each level adds 1.1 rem of indentation. In this fixture the deepest operation labels shrank to zero width, leaving users unable to distinguish them. The agent run waterfall shares the layout.

**Conditional target-size risk.** In a separate stress fixture of 11 nested requests with `invalid_api_key` statuses, the selection button fell to 1.2 px wide at depth six and zero at seven. At eight, the 21.6 px square disclosure overlapped the status button, failing the [spacing exception](https://www.w3.org/WAI/WCAG22/Understanding/target-size-minimum.html). Hit testing at its center returned the status button. Production request nesting to this depth was not verified.

Cap indentation, move status below the operation when space runs out, wrap the name and reserve at least 24 × 24 CSS px for each control. Recheck both views with deep trees. Every row must remain distinguishable and each center must activate its own action.

[WaterfallTimeline.svelte:140–165](../../console/src/lib/components/waterfall/WaterfallTimeline.svelte#L140-L165) ·
[WaterfallTimeline.svelte:180–194](../../console/src/lib/components/waterfall/WaterfallTimeline.svelte#L180-L194) ·
[WaterfallTimeline.svelte:335–381](../../console/src/lib/components/waterfall/WaterfallTimeline.svelte#L335-L381) ·
[WaterfallTimeline.svelte:537–551](../../console/src/lib/components/waterfall/WaterfallTimeline.svelte#L537-L551) ·
[TraceWaterfallPage.svelte:139–149](../../console/src/lib/features/usage/traces/TraceWaterfallPage.svelte#L139-L149) ·
[RunDetailPage.svelte:223–235](../../console/src/lib/features/agents/activity/RunDetailPage.svelte#L223-L235) ·
[WaterfallTimeline.svelte:397–415](../../console/src/lib/components/waterfall/WaterfallTimeline.svelte#L397-L415)

### D04 · Partially priced traffic looks fully priced without color

**[SC 1.4.1 Use of Color (A)](https://www.w3.org/TR/WCAG22/#use-of-color)**

A subtotal can coexist with an unpriced attempt because the queries aggregate cost and the warning flag independently. Compare rows with the same numeric cost and different `unpriced` flags, then inspect a mixed trace. In Chromium fixtures, both rows read `$0.0042`. Only the color changed from `#0a0a0a` to `#855100`. Users who miss that color can treat the subtotal as complete. Null request costs already have a text fallback.

Add visible “Partially priced” or “Unpriced” text next to the amount as appropriate, following [RequestFacts.svelte:52–60](../../console/src/lib/features/usage/history/RequestFacts.svelte#L52-L60). Check both list layouts and the trace summary with colors suppressed and through the accessibility tree.

[RequestResultsList.svelte:182–186](../../console/src/lib/features/usage/history/RequestResultsList.svelte#L182-L186) ·
[RequestResultsList.svelte:307–309](../../console/src/lib/features/usage/history/RequestResultsList.svelte#L307-L309) ·
[RequestResultsList.svelte:363–367](../../console/src/lib/features/usage/history/RequestResultsList.svelte#L363-L367) ·
[TraceWaterfallPage.svelte:117–125](../../console/src/lib/features/usage/traces/TraceWaterfallPage.svelte#L117-L125) ·
[surfaces.css:288–290](../../console/src/styles/surfaces.css#L288-L290) ·
[history.go:216–218](../../internal/usage/reports/history.go#L216-L218) ·
[traces.go:250–253](../../internal/usage/reports/traces.go#L250-L253)

### D05 · Health indicates stale readings only by color

**[SC 1.4.1 Use of Color (A)](https://www.w3.org/TR/WCAG22/#use-of-color)**

On `/health`, compare Last progress and Worker checkpoint just above 20 seconds and Oldest pending event just above 35 seconds. In a Chromium fixture at 22, 21 and 36 seconds, the ages stayed readable, but only the warning color showed each had crossed the applicable threshold. The thresholds themselves are absent, so users cannot infer which readings need attention from the times alone.

Append “Stale” to affected values and include the applicable threshold in help text. Verify the label appears at 21 or 36 seconds respectively, clears at the boundary and stays absent for unknown ages.

[ReadinessPanels.svelte:47–57](../../console/src/lib/features/health/ReadinessPanels.svelte#L47-L57) ·
[ReadinessPanels.svelte:71–85](../../console/src/lib/features/health/ReadinessPanels.svelte#L71-L85) ·
[ReadinessPanels.svelte:130–135](../../console/src/lib/features/health/ReadinessPanels.svelte#L130-L135) ·
[ReadinessPanels.svelte:209–220](../../console/src/lib/features/health/ReadinessPanels.svelte#L209-L220) ·
[staleness.ts:1–3](../../console/src/lib/features/health/staleness.ts#L1-L3) ·
[staleness.ts:26–54](../../console/src/lib/features/health/staleness.ts#L26-L54)

### D06 · Overview loses the hourly count when the pointer moves toward it

**[SC 1.4.13 Content on Hover or Focus (AA)](https://www.w3.org/TR/WCAG22/#content-on-hover-or-focus)**

With traffic on Overview, hover a populated bar without clicking. Move straight to the reading above it. In Chromium, the hour and “4 requests” disappeared as the pointer left the bars because the range input lacked focus. Magnifier users cannot follow the pointer to read that content. This fails the [hoverable condition](https://www.w3.org/WAI/WCAG22/Understanding/content-on-hover-or-focus.html#hoverable).

Handle exit on one container encompassing plot, gap and readout. Keep the current value while the pointer crosses to the text. Verify this without clicking and retain keyboard navigation and Escape dismissal.

[OverviewTraffic.svelte:34–37](../../console/src/lib/features/overview/OverviewTraffic.svelte#L34-L37) ·
[OverviewTraffic.svelte:60–84](../../console/src/lib/features/overview/OverviewTraffic.svelte#L60-L84)

### D07 · Usage chart hover replaces instructions with no dismissal from elsewhere

**[SC 1.4.13 Content on Hover or Focus (AA)](https://www.w3.org/TR/WCAG22/#content-on-hover-or-focus)**

Hover a usage bucket while keyboard focus remains outside the chart. In Chromium the metrics and request link replaced the inspection instructions. Escape left them in place because the key handler is inside the chart. Escape worked after focusing the scrubber. The [dismissal exception](https://www.w3.org/WAI/WCAG22/Understanding/content-on-hover-or-focus.html#dismissible) excludes content that replaces meaningful instructions.

Keep the instructions visible in a separate area, or listen for Escape while the hover reading is open, without moving focus. Verify the original text is available with the pointer stationary and focus still outside the chart.

[UsageChart.svelte:210–216](../../console/src/lib/features/usage/reports/UsageChart.svelte#L210-L216) ·
[UsageChart.svelte:243–253](../../console/src/lib/features/usage/reports/UsageChart.svelte#L243-L253) ·
[UsageChart.svelte:304–314](../../console/src/lib/features/usage/reports/UsageChart.svelte#L304-L314) ·
[UsageChart.svelte:372–413](../../console/src/lib/features/usage/reports/UsageChart.svelte#L372-L413)

### D08 · Pricing validation drops the identity of the invalid amount

**[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)**

On Price changes, enter a model and `-1` for **Input / million**, then create the revision. Chromium showed “Enter a non-negative decimal number.” No field was marked invalid. Users must search the entire form. The second explicit price of a rate-card fixture gave the same error and omitted the row number. The same generic error propagates from [container fees](../../console/src/lib/features/usage/pricing/priceEntry.ts#L257-L266), [tool fees](../../console/src/lib/features/usage/pricing/pricingValidation.ts#L31-L40), [tier rates](../../console/src/lib/features/usage/pricing/pricingValidation.ts#L74-L79) and [window multipliers](../../console/src/lib/features/usage/pricing/pricingValidation.ts#L129-L131).

Return the field key and applicable row indexes, name them in the error and pass it to the corresponding input. Verify a single invalid value in the second row leads users to that exact control with the correction attached.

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

In **Cost calculator → Usage → More usage**, add two named tool calls, enter zero in the second Calls field and press Quote. Chromium reported “Tool calls must be a positive whole number” without identifying a row. Separately, several distinct token checks share “Token shares must fit inside the input and output totals.” A cached audio count above the audio count can trigger this even when total inputs are sufficient.

Identify the tool and row or the offending pair of token fields. State which limit to satisfy and associate the error with the relevant input. Verify each failed rule names a correction that clears that error.

[calculatorUsage.ts:63–81](../../console/src/lib/features/usage/calculator/calculatorUsage.ts#L63-L81) ·
[calculatorUsage.ts:104–110](../../console/src/lib/features/usage/calculator/calculatorUsage.ts#L104-L110) ·
[CalculatorUsageFields.svelte:87–113](../../console/src/lib/features/usage/calculator/CalculatorUsageFields.svelte#L87-L113) ·
[CostCalculator.svelte:213–223](../../console/src/lib/features/usage/calculator/CostCalculator.svelte#L213-L223)

### D10 · Attribution filter errors omit known correction rules

**[SC 3.3.3 Error Suggestion (AA)](https://www.w3.org/TR/WCAG22/#error-suggestion)**

On Requests and Usage, expand More filters. Apply `bad key` or a 257-character value under a valid key. In Chromium both screens reported only that the entry was invalid. Users have to guess whether the character set, length or leading character caused rejection.

Explain the applicable rule next to the affected row. For example, suggest `bad_key` for the space and explain the 256-character value limit. Test invalid initials, embedded spaces, a 65-character key and an overlong value, each followed by a successful correction.

[AttributionFilterBuilder.svelte:71–87](../../console/src/lib/features/usage/AttributionFilterBuilder.svelte#L71-L87) ·
[attributionFilter.ts:8–10](../../console/src/lib/features/usage/attributionFilter.ts#L8-L10) ·
[attributionFilter.ts:72–83](../../console/src/lib/features/usage/attributionFilter.ts#L72-L83) ·
[RequestFilters.svelte:259–263](../../console/src/lib/features/usage/history/RequestFilters.svelte#L259-L263) ·
[requestListState.ts:124–129](../../console/src/lib/features/usage/history/requestListState.ts#L124-L129) ·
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

- On Playground **Audio translation**, Run test remains disabled until a route, inference API key and file are supplied. The message explaining the missing prerequisite is computed but only used to disable submission and the shortcut. “Blank fields use provider defaults” compounds the ambiguity. Chromium enabled the action after all three were supplied and disabled it again when the key was cleared. See [playgroundPlan.ts:118–133](../../console/src/lib/features/playground/playgroundPlan.ts#L118-L133), [PlaygroundComposer.svelte:360–364](../../console/src/lib/features/playground/PlaygroundComposer.svelte#L360-L364), [PlaygroundComposer.svelte:421–435](../../console/src/lib/features/playground/PlaygroundComposer.svelte#L421-L435), [PlaygroundComposer.svelte:529–564](../../console/src/lib/features/playground/PlaygroundComposer.svelte#L529-L564), [PublicKeyField.svelte:12](../../console/src/lib/features/playground/PublicKeyField.svelte#L12) and [PlaygroundComposer.svelte:1216–1222](../../console/src/lib/features/playground/PlaygroundComposer.svelte#L1216-L1222).
- On a **new Stripe meter export**, the dialog explains the required marker, yet Restricted API key has none. Chromium exposed it as optional and rejected a blank key on submission. See [ExportSinkDialog.svelte:186–197](../../console/src/lib/features/exports/ExportSinkDialog.svelte#L186-L197), [ExportSinkDialog.svelte:305–313](../../console/src/lib/features/exports/ExportSinkDialog.svelte#L305-L313) and [sinkSettings.ts:181–190](../../console/src/lib/features/exports/sinkSettings.ts#L181-L190).
- On **Price changes**, the required markers omit the need for a qualifying price. Entering just a multiplier also produces “Enter at least one price.” See [PricingRevisionForm.svelte:46–49](../../console/src/lib/features/usage/pricing/PricingRevisionForm.svelte#L46-L49), [PricingRevisionForm.svelte:95–99](../../console/src/lib/features/usage/pricing/PricingRevisionForm.svelte#L95-L99) and [pricingRevisionDraft.ts:35–61](../../console/src/lib/features/usage/pricing/pricingRevisionDraft.ts#L35-L61).

Users who need explicit instructions have to infer what to enter. Mark individual requirements both visibly and programmatically, explain the qualifying price group before its fields, and display the current reason whenever Run test is blocked. Verify users can identify each requirement before submitting, including when switching modes or editing a stored credential.

### D14 · Add tool toggles an editor without exposing its state

**[SC 4.1.2 Name, Role, Value (A)](https://www.w3.org/TR/WCAG22/#name-role-value)**

In Playground **Tools → Inline JSON**, press Enter on Add tool twice. The button toggles a form but keeps the same name and focus. Chromium exposed only “Add tool, button” in both states. With a tool already present, the next Tab reached its Remove action before the new editor. A user can close the form while trying to find it.

Bind `aria-expanded` to `toolBuilderOpen`, identify the editor with `aria-controls` when mounted and restore focus to the trigger after Save or Cancel. Verify the accessibility tree reports both transitions and keyboard users can reach the fields predictably.

[PlaygroundComposer.svelte:930–942](../../console/src/lib/features/playground/PlaygroundComposer.svelte#L930-L942) ·
[PlaygroundComposer.svelte:968–1002](../../console/src/lib/features/playground/PlaygroundComposer.svelte#L968-L1002)

### D16 · Expanded forms, prose and usage facts inherit the full table width

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)** · [W3C guidance on individual cells](https://www.w3.org/WAI/WCAG22/Understanding/reflow.html)

At 320 CSS px in Chromium, scroll to the row action and expand each detail. The [table exception](https://www.w3.org/TR/WCAG22/#reflow) applies to the data grid. These individual cells contain material that can stack. Zoomed users must pan back and forth inside the table as they read or edit.

- **Usage → Show details** produced a 1,147 px definition list inside a 286 px viewport. Most metrics were offscreen. See [UsageReport.svelte:531–539](../../console/src/lib/features/usage/reports/UsageReport.svelte#L531-L539) and [UsageReport.svelte:686–698](../../console/src/lib/features/usage/reports/UsageReport.svelte#L686-L698).
- **Rate cards → Publish revision** with explicit prices in a fixture produced a 322 px form in the same space. Markup, Effective at and the Model inputs extended to x=353 while the table ended at x=304. See [RateCardsPanel.svelte:204–217](../../console/src/lib/features/usage/pricing/RateCardsPanel.svelte#L204-L217) and [RateCardRevisionForm.svelte:137–149](../../console/src/lib/features/usage/pricing/RateCardRevisionForm.svelte#L137-L149).
- **Telemetry exports → Gaps** and **Delivery lookup** in a CloudEvents fixture produced 709 px of prose or form content. At the action's scroll position, the Attempt ID label and Look up button were offscreen to the left. See [ExportSinksPanel.svelte:272–283](../../console/src/lib/features/exports/ExportSinksPanel.svelte#L272-L283), [ExportSinkHistory.svelte:27–47](../../console/src/lib/features/exports/ExportSinkHistory.svelte#L27-L47) and [MeteringDeliveryLookup.svelte:36–53](../../console/src/lib/features/exports/MeteringDeliveryLookup.svelte#L36-L53).

Render expanded material in an adjacent panel outside the horizontal scroller, or constrain and position the detail wrapper within the visible table container. Verify at 320 px that every sentence, fact and form action can be read and operated by scrolling vertically after expansion, including from a rightmost trigger.

[tables.css:1–24](../../console/src/styles/tables.css#L1-L24)

### D17 · Hourly chart timestamps overlap when text spacing increases

**[SC 1.4.12 Text Spacing (AA)](https://www.w3.org/TR/WCAG22/#text-spacing)**

In a two-bucket hourly fixture at 540 CSS px in Chromium, the first timestamp ended at x=257 and the last started at x=308. With 1.5 line height, 2 em paragraph spacing, 0.12 em letter spacing and 0.16 em word spacing, those edges moved to 307 and 258. The labels overprinted one another by 49 px. The same issue appeared at 320 px even at default spacing. Users cannot read the plotted interval directly, though View chart data offers the individual timestamps.

![Hourly start and end timestamps overlap beneath a two-point usage chart with increased text spacing.](../images/accessibility-usage-axis.png)

Measure the rendered label widths and move endpoints to separate lines or use a shorter visible time format with the full date and timezone alongside. Verify both day and hour ranges with the spacing override at 540 and 320 px.

[UsageChart.svelte:130–144](../../console/src/lib/features/usage/reports/UsageChart.svelte#L130-L144) ·
[UsageChart.svelte:362–369](../../console/src/lib/features/usage/reports/UsageChart.svelte#L362-L369) ·
[UsageChart.svelte:534–545](../../console/src/lib/features/usage/reports/UsageChart.svelte#L534-L545)

### D18 · Billing reconciliation mixes provider headers in one row group

**[SC 1.3.1 Info and Relationships (A)](https://www.w3.org/TR/WCAG22/#info-and-relationships)** · [W3C row grouping guidance](https://www.w3.org/WAI/tutorials/tables/irregular/)

Open Billing reconciliation with two providers covering the same day. In Chromium with a fixture, both provider headings used `scope="rowgroup"` inside one `tbody`. The accessibility tree exposed a single body group containing both headings, both daily amounts and both Totals rows. The markup does not establish where the first provider's scope ends. Users navigating amounts by cell can attribute charges to the wrong provider.

Render a separate `tbody` per provider with a scoped provider header, or associate provider, day and column headers explicitly. Verify each daily amount and total has only its own provider in table navigation.

[ReconciliationPanel.svelte:67–90](../../console/src/lib/features/usage/reconciliation/ReconciliationPanel.svelte#L67-L90) ·
[ReconciliationPanel.svelte:142–180](../../console/src/lib/features/usage/reconciliation/ReconciliationPanel.svelte#L142-L180) ·
[QueryTable.svelte:163–168](../../console/src/lib/components/QueryTable.svelte#L163-L168)

### D19 · Requests and Playground expose asynchronous failures as ordinary notes

**[SC 4.1.3 Status Messages (AA)](https://www.w3.org/TR/WCAG22/#status-messages)**

In Requests, filter by a session whose summary read fails. In Chromium with a 503 fixture, focus stayed on Apply. The count updated in a live region while the summary error had only `role="note"`. Likewise, open a retained request in Playground and let its replay read fail. A simulated 404 also rendered as a note. The loading and success banners follow the same pattern. A user can miss that the composer lacks the requested content.

Announce one short status for each requested operation, including replay success or failure. Keep payload data and links outside the announcement. Verify with delayed success and error responses that focus stays put and each new outcome is exposed once.

[SessionTimeline.svelte:55–60](../../console/src/lib/features/usage/history/SessionTimeline.svelte#L55-L60) ·
[SessionTimeline.svelte:78–84](../../console/src/lib/features/usage/history/SessionTimeline.svelte#L78-L84) ·
[RequestDetailActions.svelte:54–65](../../console/src/lib/features/usage/history/RequestDetailActions.svelte#L54-L65) ·
[playgroundState.svelte.ts:988–1024](../../console/src/lib/features/playground/playgroundState.svelte.ts#L988-L1024) ·
[PlaygroundPage.svelte:115–134](../../console/src/lib/features/playground/PlaygroundPage.svelte#L115-L134) ·
[Callout.svelte:18–32](../../console/src/lib/components/Callout.svelte#L18-L32)

### D20 · Routing savings filters return empty reports silently

**[SC 4.1.3 Status Messages (AA)](https://www.w3.org/TR/WCAG22/#status-messages)**

On Routing savings, change an interval with results to one with none and select **Apply filters**. In Chromium with both reports stubbed, focus stayed on Apply filters. “No routing comparisons in this interval” and “No shadow comparisons in this interval” appeared as headings. Neither live region contained the outcome. Users listening for completion can mistake an empty report for a pending one.

Add a persistent polite status summarizing both authorized reports once their current queries settle. Verify the empty, mixed and nonempty cases, without announcing previous rows during loading. Leave the result tables out of the live region.

[RoutingReportsPage.svelte:41–63](../../console/src/lib/features/usage/reports/RoutingReportsPage.svelte#L41-L63) ·
[RoutingReportsPage.svelte:94–109](../../console/src/lib/features/usage/reports/RoutingReportsPage.svelte#L94-L109) ·
[RoutingReportsPage.svelte:142–156](../../console/src/lib/features/usage/reports/RoutingReportsPage.svelte#L142-L156) ·
[QueryTable.svelte:120–138](../../console/src/lib/components/QueryTable.svelte#L120-L138) ·
[EmptyState.svelte:7–11](../../console/src/lib/components/EmptyState.svelte#L7-L11)

### D21 · Overview refresh completion is only visible in a timestamp

**[SC 4.1.3 Status Messages (AA)](https://www.w3.org/TR/WCAG22/#status-messages)**

Activate Refresh on a populated desktop Overview. In Chromium the timestamp advanced while focus remained on the button. Its busy state cleared, but the visible “Updated” text was an ordinary span. A user listening for the updated time has to navigate away from the button to check it.

Use a persistent status for manual refresh completion, populated with the updated time once the relevant panels settle. Preserve individual failure messages. Verify a successful refresh announces the new time once and a failed panel cannot trigger a misleading all-clear.

[Overview.svelte:80–103](../../console/src/lib/features/overview/Overview.svelte#L80-L103)

## Other observed risks

### D15 · The model suffix field boundary blends into the wildcard panel

**[SC 1.4.11 Non-text Contrast (AA)](https://www.w3.org/TR/WCAG22/#non-text-contrast)**

Select a wildcard route such as `team/chat/*` in Playground. In Chromium with a wildcard fixture, the editable suffix had no border of its own. The composite field's border against its panel measured 1.27:1 in light mode (`#dedede` on `#f8f8f8`) and 1.37:1 in dark mode (`#353535` on `#1d1d1d`). The prefix separator uses the same weak color. Low-vision users can miss where fixed text ends and editing begins. The visible label and placeholder may suffice to identify the input. Treat this as a risk where the boundary is needed, as explained in the [W3C guidance on control boundaries](https://www.w3.org/WAI/WCAG22/Understanding/non-text-contrast.html).

Use `--border-field` on the outer boundary and prefix divider. Keep the keyboard focus indicator distinct. Verify at least 3:1 against adjacent surfaces in both themes with a filled suffix.

[PlaygroundComposer.svelte:460–479](../../console/src/lib/features/playground/PlaygroundComposer.svelte#L460-L479) ·
[PlaygroundComposer.svelte:1277–1284](../../console/src/lib/features/playground/PlaygroundComposer.svelte#L1277-L1284) ·
[PlaygroundComposer.svelte:1305–1342](../../console/src/lib/features/playground/PlaygroundComposer.svelte#L1305-L1342) ·
[tokens.css:10–23](../../console/src/styles/tokens.css#L10-L23)

### D22 · Batch inspection tabs need panning with increased spacing

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)** · **[SC 1.4.12 Text Spacing (AA)](https://www.w3.org/TR/WCAG22/#text-spacing)**

At 320 CSS px the inspection tabs fit at default spacing in Chromium, WebKit and Firefox. With the text spacing override in Chromium the tab strip grew to 327 px and the document to 360 px. Since scrolling still exposed the labels, this combined test alone does not establish text loss.

Allow wrapping or stack the tabs, then verify all three remain visible and arrow-key navigation still works.

[BatchJobDetail.svelte:44–49](../../console/src/lib/features/batches/BatchJobDetail.svelte#L44-L49) ·
[BatchJobDetail.svelte:299–315](../../console/src/lib/features/batches/BatchJobDetail.svelte#L299-L315) ·
[BatchJobDetail.svelte:494–514](../../console/src/lib/features/batches/BatchJobDetail.svelte#L494-L514)
