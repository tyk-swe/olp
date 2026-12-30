# Access, identity, agents and administration

[Audit scope, priorities and coverage](accessibility.md)

At [`bf61a0aa9`](https://github.com/tyk-swe/olp/tree/bf61a0aa9425b35c9be2a0e19d5c00f17a13e59c), the checks used local records, simulated responses and intercepted requests. A request capture shows what the browser would send. The source links identify the affected implementation and the repair location. W3C technique links illustrate possible repairs.

## Level A and AA findings

### A01 · One keystroke permanently deletes an evaluation test case

**[SC 3.3.4 Error Prevention (Legal, Financial, Data) (AA)](https://www.w3.org/TR/WCAG22/#error-prevention-legal-financial-data)**

On `/agents/prompts`, open a saved prompt, expand a dataset’s test cases and press Enter on **Delete**. With fixture data in Chromium, the first keypress sent a DELETE request, which the browser test intercepted. The storage operation removes the entire saved record. There is no review, correction or undo. After deleting the second of two cases, focus moved directly to the first case’s Delete button, making a second accidental deletion particularly easy.

Use the existing confirmation pattern in [PublicationEditor.svelte:154–163](../../console/src/lib/features/agents/publications/PublicationEditor.svelte#L154-L163). Identify the dataset and test case, default to Cancel and restore focus to a safe adjacent control. Verify that Escape and Cancel send zero requests, and confirming once sends one request for the reviewed case. See W3C technique [G168](https://www.w3.org/WAI/WCAG22/Techniques/general/G168).

[PromptEvalPanel.svelte:650–672](../../console/src/lib/features/agents/publications/PromptEvalPanel.svelte#L650-L672) ·
[PromptEvalPanel.svelte:262–287](../../console/src/lib/features/agents/publications/PromptEvalPanel.svelte#L262-L287) ·
[evalApi.ts:82–87](../../console/src/lib/features/agents/publications/evalApi.ts#L82-L87) ·
[storage.go:268–276](../../internal/evals/storage.go#L268-L276)

### A02 · Incorrect policy entries cannot be located from the error message

**[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)**

Two Chromium checks on the local installation returned a generic alert with no invalid control. In a project’s **Spending limits**, create two named limit templates, enter `-1` for the second weekly budget and save. The alert describes the decimal format but omits both template and period. In `/keys/new`, enter a key name, select all routes, add two pinned labels under **Attribution & Metadata**, enter `!!` for the second label, close the section and submit. The character rules appear outside the closed section with no mention of the offending field. This forces users to search multiple groups of similar inputs.

The validators lose the row, field or list when returning a single string.

- Limit templates and attribution budgets use [limitForm.ts:92–123](../../console/src/lib/features/budgets/limitForm.ts#L92-L123), [namedLimits.ts:73–84](../../console/src/lib/features/budgets/namedLimits.ts#L73-L84) and [attributionBudgetPolicy.ts:41–55](../../console/src/lib/features/access/projects/attributionBudgetPolicy.ts#L41-L55).
- API-key end-user overrides and blocked hashes, plus attribution defaults in both editors, use [policy.ts:33–46](../../console/src/lib/features/access/end-users/policy.ts#L33-L46) and [policy.ts:25–37](../../console/src/lib/features/access/attribution/policy.ts#L25-L37) respectively. The project now uses a separate [end-user directory](../../console/src/lib/features/access/projects/ProjectEndUsersPanel.svelte#L158-L173) that preserves individual custom-limit errors.
- Project route groups have the same ambiguity for malformed names and duplicate member routes in [policy.ts:6–24](../../console/src/lib/features/access/route-groups/policy.ts#L6-L24) and [GroupFields.svelte:24–45](../../console/src/lib/features/access/route-groups/GroupFields.svelte#L24-L45).

Retain field and row identifiers using the pattern in [namedLimits.ts:49–70](../../console/src/lib/features/budgets/namedLimits.ts#L49-L70). Show each error beside its control with a programmatic description and include its row and field in the summary. Expand the relevant sections before focusing the first invalid input. Verify both examples identify row two by name or position and preserve the other rows. See W3C technique [G85](https://www.w3.org/WAI/WCAG22/Techniques/general/G85).

[ProjectPolicyEditor.svelte:70–79](../../console/src/lib/features/access/projects/ProjectPolicyEditor.svelte#L70-L79) ·
[ProjectPolicyEditor.svelte:108–112](../../console/src/lib/features/access/projects/ProjectPolicyEditor.svelte#L108-L112) ·
[apiKeyPolicy.ts:304–319](../../console/src/lib/features/access/api-keys/apiKeyPolicy.ts#L304-L319) ·
[ApiKeyPolicyForm.svelte:364–367](../../console/src/lib/features/access/api-keys/ApiKeyPolicyForm.svelte#L364-L367)

### A03 · Settings push form controls off the right edge

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)**

At 320 CSS pixels in Chromium, `/settings/general` reached 355 px document width. The long option in **When rate limits can’t be checked** sets the minimum width of the control’s implicit grid track. Users at high zoom must pan across the form while scrolling down.

Set the control track to `minmax(0, 1fr)`. That change alone restored a 320 px document in the browser. Keep the full selected policy readable, for example with wrapping radio labels at narrow widths. Check both choices and the Save action without horizontal scrolling. The [segmented control now wraps](../../console/src/lib/components/SegmentedRadioGroup.svelte#L123-L139) on `/settings/configuration` and `/keys/new`. Both documents measured 320 px in the same check. See W3C technique [C32](https://www.w3.org/WAI/WCAG22/Techniques/css/C32).

[SettingsPage.svelte:43–46](../../console/src/lib/features/settings/SettingsPage.svelte#L43-L46) ·
[SettingsPage.svelte:222–233](../../console/src/lib/features/settings/SettingsPage.svelte#L222-L233) ·
[SettingsPage.svelte:341–367](../../console/src/lib/features/settings/SettingsPage.svelte#L341-L367)

### A04 · Guardrail drawers require horizontal scrolling inside the form

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)**

At 320 CSS pixels, select **New check** on `/guardrails/checks` and leave the default keyword type. The nested grids and blocked-word input expand a 304 px scroll area to 347 px, cutting into **Add** and **Save draft**. On `/guardrails/try`, the 18rem minimum track expands the same area to 323 px and clips the introductory text and right sides of fields. A page-width check alone misses both.

Use zero-minimum grid tracks for the keyword card and field group, let the chip input row shrink and cap the target grid minimum at `min(100%, 18rem)`. Retest with multiple chips and selected targets, checking the drawer’s own scroll width and rightmost controls. See W3C technique [C32](https://www.w3.org/WAI/WCAG22/Techniques/css/C32).

[GuardrailDefinitionDialog.svelte:278–315](../../console/src/lib/features/guardrails/GuardrailDefinitionDialog.svelte#L278-L315) ·
[GuardrailDefinitionDialog.svelte:557–581](../../console/src/lib/features/guardrails/GuardrailDefinitionDialog.svelte#L557-L581) ·
[GuardrailDefinitionDialog.svelte:620–629](../../console/src/lib/features/guardrails/GuardrailDefinitionDialog.svelte#L620-L629) ·
[GuardrailEvaluation.svelte:180–200](../../console/src/lib/features/guardrails/GuardrailEvaluation.svelte#L180-L200) ·
[GuardrailEvaluation.svelte:357–363](../../console/src/lib/features/guardrails/GuardrailEvaluation.svelte#L357-L363)

### A05 · A saved prompt makes the entire editor wider than the viewport

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)**

Open a saved prompt on `/agents/prompts` with three revisions, a 50/50 production split and a staging label on the first revision. At 320 CSS pixels in Chromium, the document reached 607 px. The split controls occupied 574 px, forcing horizontal panning to read revision details and reach actions.

Constrain single-column stacks in the editor to `minmax(0, 1fr)`, let their children and the selection wrapper shrink and cap the evaluation grid minimum at the available width. These temporary CSS changes reduced the document to 320 px. Opening **Compare revisions** then widened the document to 370 px. Capping the 20rem metadata track at 100% restored 320 px again ([PromptRevisionDiff.svelte:197–208](../../console/src/lib/features/agents/publications/PromptRevisionDiff.svelte#L197-L208), [PromptRevisionDiff.svelte:343–347](../../console/src/lib/features/agents/publications/PromptRevisionDiff.svelte#L343-L347)). Verify that revision details wrap and that users can reach every action in both modes without panning. See W3C technique [C32](https://www.w3.org/WAI/WCAG22/Techniques/css/C32).

[PublicationEditor.svelte:167–179](../../console/src/lib/features/agents/publications/PublicationEditor.svelte#L167-L179) ·
[PublicationEditor.svelte:420–435](../../console/src/lib/features/agents/publications/PublicationEditor.svelte#L420-L435) ·
[PromptLabelSplitPanel.svelte:271–282](../../console/src/lib/features/agents/publications/PromptLabelSplitPanel.svelte#L271-L282) ·
[PromptLabelSplitPanel.svelte:429–438](../../console/src/lib/features/agents/publications/PromptLabelSplitPanel.svelte#L429-L438) ·
[surfaces.css:10–13](../../console/src/styles/surfaces.css#L10-L13) ·
[surfaces.css:59–69](../../console/src/styles/surfaces.css#L59-L69) ·
[PromptLabelSplitPanel.svelte:342–369](../../console/src/lib/features/agents/publications/PromptLabelSplitPanel.svelte#L342-L369) ·
[PromptLabelSplitPanel.svelte:463–472](../../console/src/lib/features/agents/publications/PromptLabelSplitPanel.svelte#L463-L472) ·
[PromptEvalPanel.svelte:1028–1032](../../console/src/lib/features/agents/publications/PromptEvalPanel.svelte#L1028-L1032)

### A07 · Grader and claim-match inputs depend on disappearing examples

**[SC 3.3.2 Labels or Instructions (A)](https://www.w3.org/TR/WCAG22/#labels-or-instructions)**

Add a Regex grader in the evaluation runner on `/agents/prompts` or add a claim match on `/identity/workload`. In Chromium, the grader name and pattern have accessible names, but the only visible prompts are placeholders. Once filled, two adjacent strings are hard to distinguish. The claim editor now shows “Claim pointer” and “Expected value” as column headings on wide screens. At 320 CSS pixels, those headings disappear and the individual labels remain visually hidden. Only `/repository` and `example/repository` hint at what goes where before entry ([WorkloadMappingEditor.svelte:708–716](../../console/src/lib/features/identity/workload-issuers/WorkloadMappingEditor.svelte#L708-L716)).

Show persistent labels, including the grader type and type-specific argument. Keep examples and defaults as associated hints. Check filled, cleared and prepopulated rows at wide and narrow widths. Someone using magnification should be able to identify the input purpose without deleting the value. See W3C technique [H44](https://www.w3.org/WAI/WCAG22/Techniques/html/H44).

[PromptEvalPanel.svelte:713–757](../../console/src/lib/features/agents/publications/PromptEvalPanel.svelte#L713-L757) ·
[FormField.svelte:85–98](../../console/src/lib/components/FormField.svelte#L85-L98) ·
[InputField.svelte:55–62](../../console/src/lib/components/InputField.svelte#L55-L62) ·
[TextareaField.svelte:29–31](../../console/src/lib/components/TextareaField.svelte#L29-L31) ·
[WorkloadMappingEditor.svelte:421–458](../../console/src/lib/features/identity/workload-issuers/WorkloadMappingEditor.svelte#L421-L458)

### A08 · Save conflicts appear as passive notes

**[SC 4.1.3 Status Messages (AA)](https://www.w3.org/TR/WCAG22/#status-messages)**

On `/settings/general` change **Budget time zone** and save against an outdated version. In Chromium, a simulated HTTP 412 `etag_mismatch` left focus on Save. “Someone else changed this setting” appeared above the form as a `note` and the live regions remained empty. Screen reader users can miss both the failure and the instruction to reload.

Expose the failure text through an alert or the existing `live` option, as [prompt traffic splits now do](../../console/src/lib/features/agents/publications/PromptLabelSplitPanel.svelte#L373-L382). Identify the affected setting and keep interactive recovery controls outside the announcement. Verify that the failure and recovery instruction are conveyed once and that the keyboard can reach Reload. See W3C technique [ARIA19](https://www.w3.org/WAI/WCAG22/Techniques/aria/ARIA19).

[Callout.svelte:18–32](../../console/src/lib/components/Callout.svelte#L18-L32) ·
[SettingsPage.svelte:121–132](../../console/src/lib/features/settings/SettingsPage.svelte#L121-L132) ·
[SettingsPage.svelte:147–155](../../console/src/lib/features/settings/SettingsPage.svelte#L147-L155) ·
[SettingsPage.svelte:281–296](../../console/src/lib/features/settings/SettingsPage.svelte#L281-L296)

### A09 · Filtered lists give no accessible no-results message

**[SC 4.1.3 Status Messages (AA)](https://www.w3.org/TR/WCAG22/#status-messages)**

Filter **Runs**, **Agent-to-agent tasks** or **Investigations** to a project with no records. In Chromium, focus stayed on Filter and the only populated live text after loading was “Page 1”. On `/notifications/alerts` choose **Resolved** with no matching rows. “No matching alerts” appeared outside any live region. Users listening for results cannot tell whether the request has finished without searching the page.

The **Top tools** breakdown on `/activity/tool-calls` also omits a status for an empty result. On `/guardrails/analytics`, change only the time range to a period with no decisions. The trend uses an ordinary empty state and the breakdown’s filter flag omits the time range. In Chromium, a switch to **24h** produced both empty messages with no populated live region.

Pass the applied filter state or an explicit result message into [QueryTable.svelte:120–137](../../console/src/lib/components/QueryTable.svelte#L120-L137) and [QueryTable.svelte:185–204](../../console/src/lib/components/QueryTable.svelte#L185-L204) as demonstrated by [ToolCallsPage.svelte:272–281](../../console/src/lib/features/agents/activity/ToolCallsPage.svelte#L272-L281). The [prompt metrics view](../../console/src/lib/features/agents/publications/PromptRevisionMetrics.svelte#L125-L139) now includes its time window. Verify that applying and clearing filters produces a single settled count or no-results message, excluding stale rows. See W3C technique [ARIA22](https://www.w3.org/WAI/WCAG22/Techniques/aria/ARIA22).

[ProjectFilter.svelte:23–38](../../console/src/lib/features/agents/ProjectFilter.svelte#L23-L38) ·
[RunsPage.svelte:21–36](../../console/src/lib/features/agents/activity/RunsPage.svelte#L21-L36) ·
[TasksPage.svelte:18–34](../../console/src/lib/features/agents/activity/TasksPage.svelte#L18-L34) ·
[InvestigationsPage.svelte:29–52](../../console/src/lib/features/agents/investigations/InvestigationsPage.svelte#L29-L52) ·
[AlertFindings.svelte:89–129](../../console/src/lib/features/notifications/AlertFindings.svelte#L89-L129) ·
[ToolCallsAnalyticsPanel.svelte:168–190](../../console/src/lib/features/agents/activity/ToolCallsAnalyticsPanel.svelte#L168-L190) ·
[GuardrailAnalytics.svelte:104–113](../../console/src/lib/features/guardrails/GuardrailAnalytics.svelte#L104-L113) ·
[GuardrailAnalytics.svelte:416–420](../../console/src/lib/features/guardrails/GuardrailAnalytics.svelte#L416-L420) ·
[GuardrailAnalytics.svelte:466–476](../../console/src/lib/features/guardrails/GuardrailAnalytics.svelte#L466-L476)

### A10 · Guardrail preview announces the count but omits conflicts

**[SC 4.1.3 Status Messages (AA)](https://www.w3.org/TR/WCAG22/#status-messages)**

Run **Preview guardrails** on `/guardrails/preview` with a stale serving release and an incompatible chain. With an intercepted response, Chromium exposed “Preview complete. Serving release 42 with 1 guardrail.” as the only live text. The stale-release and conflict messages were notes. The partial-visibility branch also omits the limitation from the announcement. A count alone can sound like a complete, current result.

Include stale status, limited visibility and the applicable compatibility outcome in the existing atomic summary. Check stale, partial, incompatible and compatible responses individually. Each summary should reflect the visible result without reading out the table. See W3C technique [ARIA22](https://www.w3.org/WAI/WCAG22/Techniques/aria/ARIA22).

[GuardrailPreview.svelte:188–194](../../console/src/lib/features/guardrails/GuardrailPreview.svelte#L188-L194) ·
[GuardrailPreview.svelte:280–307](../../console/src/lib/features/guardrails/GuardrailPreview.svelte#L280-L307) ·
[Callout.svelte:18–32](../../console/src/lib/components/Callout.svelte#L18-L32)

### A11 · Agent checks stop announcing before the result

**[SC 4.1.3 Status Messages (AA)](https://www.w3.org/TR/WCAG22/#status-messages)**

On `/agents/grants` choose a consumer key with no eligible agents, or compare identical prompt versions on `/agents/prompts`. In Chromium with fixtures, both “No eligible agents” and “No differences” appeared as ordinary paragraphs outside any live region. Screen reader users must search for the outcome after the action.

On `/activity/tasks/[taskId]`, press Enter on **Fetch remote status**. With a delayed fixture response in Chromium and WebKit, “Remote state completed” and its retrieval time appeared below the actions. Focus fell to the document body, all live regions were empty and the next Tab reached **Cancel remote task**. A user who missed the result could try to cancel work that has already finished. See [TaskDetailPage.svelte:22–27](../../console/src/lib/features/agents/activity/TaskDetailPage.svelte#L22-L27) and [TaskDetailPage.svelte:165–192](../../console/src/lib/features/agents/activity/TaskDetailPage.svelte#L165-L192).

The API-key connection helper also ends its search with a plain “No compatible route” paragraph when an example is unavailable ([ApiKeyConnectSection.svelte:31–40](../../console/src/lib/features/access/api-keys/ApiKeyConnectSection.svelte#L31-L40), [ApiKeySecretDialog.svelte:167–175](../../console/src/lib/features/access/api-keys/ApiKeySecretDialog.svelte#L167-L175)). Test that transition with a delayed empty catalog. [MCP catalog review](../../console/src/lib/features/agents/servers/MCPCatalogReview.svelte#L104-L117) now exposes its matching result as a status.

Use a persistent status element such as [StatusAnnouncer.svelte:19–45](../../console/src/lib/components/StatusAnnouncer.svelte#L19-L45) for each short message. Retain focus on Fetch during the check. Verify that the remote state, zero-agent, no-route and no-differences outcomes are announced once on completion, including when the check is repeated. Keep full JSON and comparison details outside the announcement. See W3C technique [ARIA22](https://www.w3.org/WAI/WCAG22/Techniques/aria/ARIA22).

[DelegationConsent.svelte:244–260](../../console/src/lib/features/agents/grants/DelegationConsent.svelte#L244-L260) ·
[DelegationConsent.svelte:311–315](../../console/src/lib/features/agents/grants/DelegationConsent.svelte#L311-L315) ·
[PromptRevisionDiff.svelte:113–141](../../console/src/lib/features/agents/publications/PromptRevisionDiff.svelte#L113-L141)

### A12 · Bulk selection totals are silent

**[SC 4.1.3 Status Messages (AA)](https://www.w3.org/TR/WCAG22/#status-messages)**

Use Space on the select-all checkbox in `/keys` or `/members/people`. Chromium showed “2 selected” for two keys, while the only populated live text was “Page 1”. Both views put the total in a plain `strong` element when the toolbar appears. The checkbox state is exposed, but its aggregate result is absent from the live text. A user preparing to revoke keys or deactivate members can miss how many records will be affected.

Keep a dedicated atomic status mounted outside each conditional toolbar and update it with the count and entity type. Verify one announcement after select-all, individual changes and clearing selection. Keep the toolbar controls outside that status. See W3C technique [ARIA22](https://www.w3.org/WAI/WCAG22/Techniques/aria/ARIA22).

[ApiKeyInventory.svelte:490–501](../../console/src/lib/features/access/api-keys/ApiKeyInventory.svelte#L490-L501) ·
[MembersPanel.svelte:210–232](../../console/src/lib/features/identity/users/MembersPanel.svelte#L210-L232) ·
[BulkActionBar.svelte:12–19](../../console/src/lib/components/BulkActionBar.svelte#L12-L19)

### A13 · Blank notification edits leave Save enabled and silently fail

**[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)** · **[SC 3.3.3 Error Suggestion (AA)](https://www.w3.org/TR/WCAG22/#error-suggestion)**

Edit an existing resource on `/notifications/destinations` or `/notifications/rules`, replace its name with spaces and press Save. With a local rule and a fixture destination, Chromium remained on Save with no request, invalid field or explanatory text. These button handlers detect the missing values and return before validation. A cleared destination URL follows the same path. Users cannot tell whether their changes were recorded.

Keep permission and pending checks separate. Put the trimmed required-value checks into the validators already connected to each row. Give the offending control an explicit message such as “Enter a destination name” and use the existing first-error focus path. Verify each empty and whitespace-only case, then correct it and confirm one save is attempted. See W3C techniques [G83](https://www.w3.org/WAI/WCAG22/Techniques/general/G83) and [ARIA21](https://www.w3.org/WAI/WCAG22/Techniques/aria/ARIA21).

[NotificationDestinations.svelte:75–81](../../console/src/lib/features/notifications/NotificationDestinations.svelte#L75-L81) ·
[NotificationDestinations.svelte:171–192](../../console/src/lib/features/notifications/NotificationDestinations.svelte#L171-L192) ·
[NotificationDestinations.svelte:245–255](../../console/src/lib/features/notifications/NotificationDestinations.svelte#L245-L255) ·
[NotificationRules.svelte:170–177](../../console/src/lib/features/notifications/NotificationRules.svelte#L170-L177) ·
[NotificationRuleEditRow.svelte:41–44](../../console/src/lib/features/notifications/NotificationRuleEditRow.svelte#L41-L44) ·
[NotificationRuleEditRow.svelte:90–105](../../console/src/lib/features/notifications/NotificationRuleEditRow.svelte#L90-L105)

### A14 · Incomplete numbers silently become absent limits and filters

**[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)** · **[SC 3.3.3 Error Suggestion (AA)](https://www.w3.org/TR/WCAG22/#error-suggestion)**

On `/keys/new`, supply a name, select all routes and type `12e` into Requests per minute. Chromium sets `validity.badInput` and reports an empty DOM value. The form bypasses native submission checks, so the application interprets the malformed number as an intentional blank. Open **Additional rate & budget limits** and **Workflow run limits**. Entering `12e` in all seven number fields sent nulls for requests, tokens and concurrency and a null workflow policy. A user can submit fewer safeguards than intended without any field error. See [apiKeyPolicy.ts:121–124](../../console/src/lib/features/access/api-keys/apiKeyPolicy.ts#L121-L124), [apiKeyPolicy.ts:152–155](../../console/src/lib/features/access/api-keys/apiKeyPolicy.ts#L152-L155) and [apiKeyPolicy.ts:236–260](../../console/src/lib/features/access/api-keys/apiKeyPolicy.ts#L236-L260).

On `/investigations/new` the same test on minimum and maximum duration sent an empty filters object. The form checks incomplete dates only, then treats empty numbers as optional in [InvestigationNewPage.svelte:119–141](../../console/src/lib/features/agents/investigations/InvestigationNewPage.svelte#L119-L141), [InvestigationNewPage.svelte:161–196](../../console/src/lib/features/agents/investigations/InvestigationNewPage.svelte#L161-L196) and [investigationDraft.ts:34–43](../../console/src/lib/features/agents/investigations/investigationDraft.ts#L34-L43).

On `/routes/new`, enter a model slug, select a model on each of two targets and use transformed fidelity with Gateway execution. Expand Target options and Failover, enable the Connection failures retry rule and add a selector with a target route. Leave priority valid and type `12e` into the other 18 number fields. In Chromium, all 18 reported `badInput`, but **Save & publish** sent the values below. The same input in Priority blocked submission and identified target 1. The [target validator](../../console/src/lib/features/routes/drafts/routeEditor.ts#L36-L52) skips null weights and timeouts.

- Null workflow limits, request size and retry values came from [RouteToolExecutionEditor.svelte:58–67](../../console/src/lib/features/routes/drafts/RouteToolExecutionEditor.svelte#L58-L67), [RouteResilienceEditor.svelte:186–201](../../console/src/lib/features/routes/drafts/RouteResilienceEditor.svelte#L186-L201), [RouteResilienceEditor.svelte:268–295](../../console/src/lib/features/routes/drafts/RouteResilienceEditor.svelte#L268-L295) and [routeDraftInput.ts:26–48](../../console/src/lib/features/routes/drafts/routeDraftInput.ts#L26-L48).
- Zero overall deadline, maximum attempts, weight and attempt timeout, plus a null shadow sample, came from [RouteDraftEditor.svelte:129–155](../../console/src/lib/features/routes/drafts/RouteDraftEditor.svelte#L129-L155), [RouteTargets.svelte:144–164](../../console/src/lib/features/routes/drafts/RouteTargets.svelte#L144-L164), [RouteTargets.svelte:175–190](../../console/src/lib/features/routes/drafts/RouteTargets.svelte#L175-L190) and [routeDraftInput.ts:8–12](../../console/src/lib/features/routes/drafts/routeDraftInput.ts#L8-L12), [routeDraftInput.ts:51–58](../../console/src/lib/features/routes/drafts/routeDraftInput.ts#L51-L58).
- Selector token bounds disappeared from the conditions in [RouteResilienceEditor.svelte:373–392](../../console/src/lib/features/routes/drafts/RouteResilienceEditor.svelte#L373-L392) and [routeSelectors.ts:118–125](../../console/src/lib/features/routes/drafts/routeSelectors.ts#L118-L125).

On `/settings/routing`, open **More routing options**. Enter 40 for preferred maximum latency and 20 for preferred minimum throughput. Replace them with `12e` and `-9`, respectively. Chromium showed no error and the intercepted policy PUT omitted both preferences. [RoutingPreferencesForm.svelte:43–49](../../console/src/lib/features/routes/routing/RoutingPreferencesForm.svelte#L43-L49) and [79–86](../../console/src/lib/features/routes/routing/RoutingPreferencesForm.svelte#L79-L86) delete a preference for both blank and invalid input. See the [performance fields](../../console/src/lib/features/routes/routing/RoutingPreferencesForm.svelte#L187-L213), [policy serialization](../../console/src/lib/features/routes/routing/RoutingPolicyEditor.svelte#L212-L224) and [form validation mode](../../console/src/lib/features/routes/routing/RoutingPolicyEditor.svelte#L389-L402).

Retain raw numeric input until validation. Check `validity.badInput`, range and integer constraints before dropping a value or serializing it. Identify the field and explain the accepted numeric range and format. Test incomplete, deliberately cleared and valid values separately. Only valid values and intentional clears of optional fields should reach the API. See W3C technique [G85](https://www.w3.org/WAI/WCAG22/Techniques/general/G85).

[ApiKeyPolicyForm.svelte:154–158](../../console/src/lib/features/access/api-keys/ApiKeyPolicyForm.svelte#L154-L158) ·
[ApiKeyPolicyForm.svelte:187–189](../../console/src/lib/features/access/api-keys/ApiKeyPolicyForm.svelte#L187-L189) ·
[ApiKeyRateFields.svelte:53–63](../../console/src/lib/features/access/api-keys/ApiKeyRateFields.svelte#L53-L63) ·
[ApiKeyRateFields.svelte:88–108](../../console/src/lib/features/access/api-keys/ApiKeyRateFields.svelte#L88-L108) ·
[RunLimits.svelte:13–39](../../console/src/lib/features/budgets/RunLimits.svelte#L13-L39) ·
[ApiKeyRateFields.svelte:190–203](../../console/src/lib/features/access/api-keys/ApiKeyRateFields.svelte#L190-L203)

### A15 · Investigation errors direct users to the wrong filter

**[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)** · **[SC 3.3.3 Error Suggestion (AA)](https://www.w3.org/TR/WCAG22/#error-suggestion)**

On `/investigations/new`, select a project, enter a summary and set Run ID to `bogus`. The server rejects a malformed UUID under the generic `filters` key. Replaying that HTTP 422 response in Chromium marked and focused **From**, while **Run ID** had no error. The message listed five filter categories without giving the expected UUID format. In a separate check, leaving only **To** partially filled produced “Finish or clear the date and time fields” without identifying either date ([InvestigationNewPage.svelte:123–127](../../console/src/lib/features/agents/investigations/InvestigationNewPage.svelte#L123-L127), [dateInput.ts:3–7](../../console/src/lib/editing/dateInput.ts#L3-L7)).

Validate the run identifier before submission and return field-specific errors from the API. Put genuinely group-wide messages on the filter group. Associate incomplete dates with the actual invalid input. Verify malformed Run ID and partial To each identify and focus only that field, with a usable correction. See W3C technique [G85](https://www.w3.org/WAI/WCAG22/Techniques/general/G85).

[investigationDraft.ts:20–24](../../console/src/lib/features/agents/investigations/investigationDraft.ts#L20-L24) ·
[investigationDraft.ts:64–86](../../console/src/lib/features/agents/investigations/investigationDraft.ts#L64-L86) ·
[InvestigationNewPage.svelte:145–155](../../console/src/lib/features/agents/investigations/InvestigationNewPage.svelte#L145-L155) ·
[InvestigationNewPage.svelte:175–179](../../console/src/lib/features/agents/investigations/InvestigationNewPage.svelte#L175-L179) ·
[api.go:67–73](../../internal/agents/investigations/api.go#L67-L73) ·
[api.go:85–95](../../internal/agents/investigations/api.go#L85-L95)

### A16 · One password error marks all three fields invalid

**[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)** · **[SC 1.3.1 Info and Relationships (A)](https://www.w3.org/TR/WCAG22/#info-and-relationships)**

On `/settings/profile`, enter a current password and matching five-character new passwords, then press **Change password**. Chromium exposed all three controls as invalid, each described by “Use at least 12 characters.” Leaving the current password blank produced a clear request for the current password, but the UI also associated that message with both new-password controls. A screen reader user receives contradictory correction instructions while moving between fields.

Preserve the field identity from the password policy, attach the length error to New password and the mismatch error to confirmation, and reserve the form summary for failures affecting the whole operation. Verify each error independently and ensure unrelated inputs keep their normal descriptions. See W3C technique [ARIA21](https://www.w3.org/WAI/WCAG22/Techniques/aria/ARIA21).

[validation.ts:11–23](../../console/src/lib/features/identity/profile/validation.ts#L11-L23) ·
[ProfilePage.svelte:234–246](../../console/src/lib/features/identity/profile/ProfilePage.svelte#L234-L246) ·
[LocalPasswordPanel.svelte:62–86](../../console/src/lib/features/identity/profile/LocalPasswordPanel.svelte#L62-L86) ·
[FormField.svelte:51–64](../../console/src/lib/components/FormField.svelte#L51-L64)

### A17 · The notification silence form spans the entire data table

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)**

On `/notifications/rules` edit a project-scoped route latency rule with a webhook destination at 320 CSS pixels. Chromium measured a 701 px silence editor inside a 286 px table viewport with fixture data. The help sentence alone occupied 395 px on one line and the form measured 664 px. Reading the instruction and using the dates requires panning inside a single cell. The [W3C’s reflow guidance](https://www.w3.org/WAI/WCAG22/Understanding/reflow.html) distinguishes a data table from the ordinary content of its cells.

Move the editor outside the scrolling table or size a sticky wrapper to the table viewport using the pattern in [AuditPage.svelte:360–370](../../console/src/lib/features/access/audit/AuditPage.svelte#L360-L370), accounting for cell padding. Verify that both dates, help, errors and Schedule silence remain readable at either end of the table’s horizontal scroll. See W3C technique [C32](https://www.w3.org/WAI/WCAG22/Techniques/css/C32).

[NotificationRules.svelte:350–367](../../console/src/lib/features/notifications/NotificationRules.svelte#L350-L367) ·
[RuleSilenceEditor.svelte:96–100](../../console/src/lib/features/notifications/RuleSilenceEditor.svelte#L96-L100) ·
[RuleSilenceEditor.svelte:118–166](../../console/src/lib/features/notifications/RuleSilenceEditor.svelte#L118-L166) ·
[tables.css:1–16](../../console/src/styles/tables.css#L1-L16)

### A18 · Repeated policy fields lack their row context

**[SC 1.3.1 Info and Relationships (A)](https://www.w3.org/TR/WCAG22/#info-and-relationships)**

Add two limit templates in project **Spending limits**. Chromium exposed one group containing repeated sets of “Weekly budget”, “Monthly budget” and “Remove template” controls. Borders separate rows visually, but the row name and membership are unavailable when navigating between controls. The same component renders per-route and per-model limits in [ApiKeyPolicyForm.svelte:328–347](../../console/src/lib/features/access/api-keys/ApiKeyPolicyForm.svelte#L328-L347).

Other visual rows repeat controls inside generic containers. Check threshold alerts ([InlineThresholdAlerts.svelte:139–172](../../console/src/lib/features/budgets/InlineThresholdAlerts.svelte#L139-L172), [InlineThresholdAlerts.svelte:189–226](../../console/src/lib/features/budgets/InlineThresholdAlerts.svelte#L189-L226)), attribution budgets ([AttributionBudgetFields.svelte:24–52](../../console/src/lib/features/access/projects/AttributionBudgetFields.svelte#L24-L52)), route groups ([GroupFields.svelte:24–48](../../console/src/lib/features/access/route-groups/GroupFields.svelte#L24-L48)), pinned labels ([AttributionFields.svelte:29–43](../../console/src/lib/features/access/attribution/AttributionFields.svelte#L29-L43)), SCIM memberships ([ScimPage.svelte:148–167](../../console/src/lib/features/identity/scim/ScimPage.svelte#L148-L167)) and regex rules ([GuardrailDefinitionDialog.svelte:335–385](../../console/src/lib/features/guardrails/GuardrailDefinitionDialog.svelte#L335-L385)).

Use a fieldset and legend or a named group for each row. Include its stable name or position. Add that context to bare removal controls and preserve the contextual names already provided by the attribution, route group and SCIM editors. Follow [PublicationPromptFields.svelte:30–48](../../console/src/lib/features/agents/publications/PublicationPromptFields.svelte#L30-L48). Verify that moving directly between corresponding fields distinguishes the two rows before and after removal. See W3C technique [H71](https://www.w3.org/WAI/WCAG22/Techniques/html/H71).

[NamedLimitFields.svelte:45–51](../../console/src/lib/features/budgets/NamedLimitFields.svelte#L45-L51) ·
[NamedLimitFields.svelte:84–108](../../console/src/lib/features/budgets/NamedLimitFields.svelte#L84-L108) ·
[NamedLimitFields.svelte:127–133](../../console/src/lib/features/budgets/NamedLimitFields.svelte#L127-L133) ·
[LimitFields.svelte:21–36](../../console/src/lib/features/budgets/LimitFields.svelte#L21-L36)

### A19 · A rejected workload issuer locks the fields and drops the field name

**[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)**

Under **New issuer** on `/identity/workload`, use a valid Issuer URL and enter `bad` for JWKS URL. Replaying the server’s `jwks_url` validation response in Chromium focused the instruction to use an absolute HTTP or HTTPS URL. Both URL fields were disabled, neither was marked invalid, and Retry save would resubmit the same locked values. **Edit configuration** now unlocks the draft but clears the error and focuses Name. The user still has to guess which URL failed. The same handler receives indexed mapping failures ([config.go:92–108](../../internal/identity/workload/config.go#L92-L108)).

Preserve the draft and release the lock on a definitive validation rejection. Map field names and mapping indices to visible messages in [IssuerFields.svelte:23–37](../../console/src/lib/features/identity/workload-issuers/IssuerFields.svelte#L23-L37) and [WorkloadMappingEditor.svelte:321–362](../../console/src/lib/features/identity/workload-issuers/WorkloadMappingEditor.svelte#L321-L362). Retain safe retry behavior for ambiguous network failures. Verify that correcting only the flagged field succeeds without re-entering the rest. See W3C technique [G85](https://www.w3.org/WAI/WCAG22/Techniques/general/G85).

[issuerDraft.ts:48–65](../../console/src/lib/features/identity/workload-issuers/issuerDraft.ts#L48-L65) ·
[WorkloadIssuersPage.svelte:50–85](../../console/src/lib/features/identity/workload-issuers/WorkloadIssuersPage.svelte#L50-L85) ·
[WorkloadIssuersPage.svelte:182–203](../../console/src/lib/features/identity/workload-issuers/WorkloadIssuersPage.svelte#L182-L203) ·
[config.go:73–77](../../internal/identity/workload/config.go#L73-L77) ·
[httpkit.go:53–57](../../internal/access/httpkit/httpkit.go#L53-L57)

### A20 · Notification thresholds omit the expected scale and discard correction advice

**[SC 3.3.2 Labels or Instructions (A)](https://www.w3.org/TR/WCAG22/#labels-or-instructions)** · **[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)** · **[SC 3.3.3 Error Suggestion (AA)](https://www.w3.org/TR/WCAG22/#error-suggestion)**

Create a **Provider error rate** rule at `/notifications/rules` and enter `5` intending five percent. The fields say “Default” and omit the fractional scale. Client validation skips decimal fields. The server detects a threshold above one and replaces its specific reason with “The rule configuration is invalid for its event.” Replaying that response in Chromium focused the generic error, leaving all configuration fields unmarked. The same parser also knows when a recovery threshold is too high.

Add an explicit example such as “Enter 0.05 for 5%” and explain the recovery bound. Preserve the offending field and safe correction text across the API and both editors. Verify that entering 5 identifies the error-rate field, 0.05 works with a lower recovery threshold, and an equal recovery threshold identifies the recovery field. See W3C technique [G85](https://www.w3.org/WAI/WCAG22/Techniques/general/G85).

[NotificationRuleDialog.svelte:134–143](../../console/src/lib/features/notifications/NotificationRuleDialog.svelte#L134-L143) ·
[NotificationRuleEditRow.svelte:48–62](../../console/src/lib/features/notifications/NotificationRuleEditRow.svelte#L48-L62) ·
[ruleDraft.ts:59–68](../../console/src/lib/features/notifications/ruleDraft.ts#L59-L68) ·
[ruleDraft.ts:221–241](../../console/src/lib/features/notifications/ruleDraft.ts#L221-L241) ·
[configuration.go:269–273](../../internal/notifications/configuration.go#L269-L273) ·
[configuration.go:292–307](../../internal/notifications/configuration.go#L292-L307) ·
[rules.go:104–107](../../internal/notifications/admin/rules.go#L104-L107)

### A25 · Guardrail trend values require a pointer

**[SC 1.1.1 Non-text Content (A)](https://www.w3.org/TR/WCAG22/#non-text-content)** · **[SC 2.1.1 Keyboard (A)](https://www.w3.org/TR/WCAG22/#keyboard)**

On `/guardrails/analytics` select **Triggered** with three daily buckets. In Chromium and WebKit, the figure exposed the generic image name “Guardrail analytics time-series chart”, the range endpoints and a maximum of 7. The individual values 3, 7 and 6 were in SVG bar titles. None of the bars could receive keyboard focus. The breakdown table groups by dimension and does not give the time series. Someone using a keyboard or screen reader cannot inspect which day spiked or by how much.

At 320 CSS pixels the 352 px chart also exceeded its 286 px frame. Chromium let Tab reach the frame and Right Arrow scroll it. In WebKit Tab went directly from the trend metric to the breakdown options and Right Arrow changed the breakdown.

Give the figure a metric-specific description and place a labelled, keyboard-accessible table of dates and values beside it, optionally behind a disclosure. If scrolling remains, make the frame keyboard reachable with visible focus. Test all four metrics with a middle peak, zeros and missing latency. Verify every value is available without hover and matches the selected metric. See W3C techniques [G73](https://www.w3.org/WAI/WCAG22/Techniques/general/G73) and [G202](https://www.w3.org/WAI/WCAG22/Techniques/general/G202).

[GuardrailAnalytics.svelte:115–145](../../console/src/lib/features/guardrails/GuardrailAnalytics.svelte#L115-L145) ·
[GuardrailAnalytics.svelte:402–446](../../console/src/lib/features/guardrails/GuardrailAnalytics.svelte#L402-L446) ·
[GuardrailAnalytics.svelte:451–485](../../console/src/lib/features/guardrails/GuardrailAnalytics.svelte#L451-L485) ·
[GuardrailAnalytics.svelte:619–641](../../console/src/lib/features/guardrails/GuardrailAnalytics.svelte#L619-L641)

### A26 · Empty guardrail outcomes have low contrast

**[SC 1.4.3 Contrast (Minimum) (AA)](https://www.w3.org/TR/WCAG22/#contrast-minimum)**

On `/guardrails/analytics` inspect a zero-count outcome such as **Annotated** in the outcome breakdown. Applying 65% opacity to the entire tile reduced the 12 px percentage to 3.23:1 in light mode (`#8f8f8f` on `#ffffff`) and 3.89:1 in dark mode (`#757575` on `#171717`). The tile is a static report value, so the inactive-control exception does not apply. Low-vision readers can miss the distinction between zero and a missing figure.

Remove the opacity from report text. If the design needs to de-emphasize empty outcomes, change the surrounding border or surface. With opacity restored to 1 in Chromium, axe no longer flagged the percentage in either theme. Verify all labels, count text and percentages on empty tiles reach 4.5:1 for normal text. See W3C technique [G18](https://www.w3.org/WAI/WCAG22/Techniques/general/G18).

[GuardrailAnalytics.svelte:381–398](../../console/src/lib/features/guardrails/GuardrailAnalytics.svelte#L381-L398) ·
[GuardrailAnalytics.svelte:605–615](../../console/src/lib/features/guardrails/GuardrailAnalytics.svelte#L605-L615)

### A27 · Guardrail analytics does not identify the invalid date

**[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)**

On `/guardrails/analytics` keep **From** valid, clear **To** and choose **Apply**. Chromium exposed a single alert, “Enter valid start and end timestamps.” Neither field was marked invalid. The validator combines the two failures and the alert uses different names from the visible labels. Users must recheck both fields to tell which needs correction.

Validate each timestamp separately. Pass the appropriate error to each `DateTimeField` and identify the actual control by its visible name, for example “Enter an end date and time in the To field.” Keep the range-order check for two valid dates. Clear each endpoint separately, then both, and verify the summary and field descriptions identify exactly those missing. See W3C techniques [G83](https://www.w3.org/WAI/WCAG22/Techniques/general/G83) and [ARIA21](https://www.w3.org/WAI/WCAG22/Techniques/aria/ARIA21).

[GuardrailAnalytics.svelte:158–163](../../console/src/lib/features/guardrails/GuardrailAnalytics.svelte#L158-L163) ·
[GuardrailAnalytics.svelte:238–254](../../console/src/lib/features/guardrails/GuardrailAnalytics.svelte#L238-L254) ·
[GuardrailAnalytics.svelte:314–318](../../console/src/lib/features/guardrails/GuardrailAnalytics.svelte#L314-L318) ·
[guardrailAnalyticsState.ts:100–114](../../console/src/lib/features/guardrails/guardrailAnalyticsState.ts#L100-L114) ·
[DateTimeField.svelte:48–53](../../console/src/lib/components/DateTimeField.svelte#L48-L53)

### A28 · The alert bell stops announcing after loading

**[SC 4.1.3 Status Messages (AA)](https://www.w3.org/TR/WCAG22/#status-messages)**

Open **Alerts** in the console header with a delayed, empty preview response. Chromium placed focus on the dialog and exposed “Loading open alerts…” as a status. After the response, focus stayed on the dialog. “No open alerts” replaced the skeleton as an ordinary paragraph and no live text remained. The error branch uses the same markup. A user listening for completion can miss a failure or keep waiting for the result.

Keep a status region mounted inside the dialog. Update it with the loading text and then the empty result, count or failure. Avoid announcing individual alert details. Retest with delayed empty, populated and failed requests. Confirm one final message per opening and that Escape still returns focus to the bell. See W3C technique [ARIA22](https://www.w3.org/WAI/WCAG22/Techniques/aria/ARIA22).

[AppShell.svelte:116–126](../../console/src/lib/shell/AppShell.svelte#L116-L126) ·
[AlertBell.svelte:23–37](../../console/src/lib/features/notifications/AlertBell.svelte#L23-L37) ·
[AlertBell.svelte:82–104](../../console/src/lib/features/notifications/AlertBell.svelte#L82-L104) ·
[Skeleton.svelte:11–17](../../console/src/lib/components/Skeleton.svelte#L11-L17)

### I01 · The MFA method picker is blank while verification uses a recovery code

**[SC 4.1.2 Name, Role, Value (A)](https://www.w3.org/TR/WCAG22/#name-role-value)**

Open a sign-in challenge with recovery codes and a security key available, without an authenticator app. The server can return these two methods in that order. With this fixture, Chromium, Firefox and WebKit exposed **Verification method** with an empty value and no selected option (`selectedIndex === -1`). The picker binds to `totp` while the verification logic falls back to the first available method. All three intercepted requests submitted `recovery`. A user checking the picker cannot determine that verification will use a single-use code.

Initialize the picker from the available methods and use the same state for the selected option, input and submission. Verify that the accessible value and submitted method agree on opening, after switching methods and after a failed attempt. See W3C technique [H91](https://www.w3.org/WAI/WCAG22/Techniques/html/H91).

[state.go:200–215](../../internal/identity/mfa/state.go#L200-L215) ·
[state.go:237–249](../../internal/identity/mfa/state.go#L237-L249) ·
[MFAFlow.svelte:44–52](../../console/src/lib/features/identity/mfa/MFAFlow.svelte#L44-L52) ·
[MFAFlow.svelte:81–84](../../console/src/lib/features/identity/mfa/MFAFlow.svelte#L81-L84) ·
[MFAFlow.svelte:137–165](../../console/src/lib/features/identity/mfa/MFAFlow.svelte#L137-L165)

### I02 · MFA can open with keyboard focus outside the visible dialog content

**[SC 2.4.7 Focus Visible (AA)](https://www.w3.org/TR/WCAG22/#focus-visible)**

In WebKit at 320 × 256 CSS px, visit `/login?reason=expired`, submit the empty form once, then fill both fields, Tab to **Sign in** and press Enter. With an authenticator-app and recovery-code challenge fixture, the focused code input matched `:focus-visible` but sat at y=283–327. The dialog’s scrollable content was visible only at y=157–243. The user had to type or scroll to find focus. The field was visible in Chromium and Firefox.

After the modal has laid out, reveal the autofocus target inside its scroll container. Use `scrollIntoView({ block: 'nearest' })` if it is outside the visible area. Reserve space for the outline too. Check the initial ring before typing, including after a failed submission. See W3C technique [G195](https://www.w3.org/WAI/WCAG22/Techniques/general/G195).

[LoginPage.svelte:104–144](../../console/src/lib/features/identity/login/LoginPage.svelte#L104-L144) ·
[MFAFlow.svelte:137–163](../../console/src/lib/features/identity/mfa/MFAFlow.svelte#L137-L163) ·
[Dialog.svelte:48–54](../../console/src/lib/components/Dialog.svelte#L48-L54) ·
[Dialog.svelte:275–281](../../console/src/lib/components/Dialog.svelte#L275-L281)

### I03 · Replacing recovery codes sends keyboard users back to navigation

**[SC 2.4.3 Focus Order (A)](https://www.w3.org/TR/WCAG22/#focus-order)**

On `/settings/profile`, choose **Replace recovery codes**, confirm and complete MFA. With simulated challenge and replacement responses in Chromium, Firefox and WebKit, focus fell to the document body. The next in-page Tab stop was **Skip to main content**. The codes appear in a new field beside the disabled opener with no focus handoff. Users can miss the replacement codes and leave the page after the old codes have stopped working.

After rendering the result, focus a short heading before the readonly field, with a non-secret instruction to save the new codes. Return focus to **Replace recovery codes** after acknowledgement. Verify that keyboard users reach the field and acknowledgement in sequence without traversing navigation, and keep codes out of live announcements. See W3C technique [G59](https://www.w3.org/WAI/WCAG22/Techniques/general/G59).

[MFAPanel.svelte:60–63](../../console/src/lib/features/identity/mfa/MFAPanel.svelte#L60-L63) ·
[MFAPanel.svelte:143–161](../../console/src/lib/features/identity/mfa/MFAPanel.svelte#L143-L161) ·
[MFAPanel.svelte:205–223](../../console/src/lib/features/identity/mfa/MFAPanel.svelte#L205-L223) ·
[MFAConfirmationHost.svelte:19–33](../../console/src/lib/features/identity/mfa/MFAConfirmationHost.svelte#L19-L33) ·
[Dialog.svelte:48–58](../../console/src/lib/components/Dialog.svelte#L48-L58)

### I04 · A long authenticator name pushes profile controls offscreen

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)**

At 320 CSS px, open `/settings/profile` with a factor named `MFA-` followed by 60 lowercase x characters. The form permits 100 characters. This fixture produced document widths of 514 px in Chromium, 525 px in Firefox and 524 px in WebKit. The name appears in both the list and the Remove button, requiring horizontal panning within the profile.

Allow long words to break in the authenticator row and button. A temporary `overflow-wrap: anywhere` on the MFA section restored 320 px document width in all three engines. Retest the longest permitted name and ensure its full text and Remove action remain readable. See W3C technique [G204](https://www.w3.org/WAI/WCAG22/Techniques/general/G204).

[manage.go:147](../../internal/identity/mfa/manage.go#L147) ·
[MFAPanel.svelte:182–200](../../console/src/lib/features/identity/mfa/MFAPanel.svelte#L182-L200) ·
[MFAPanel.svelte:251](../../console/src/lib/features/identity/mfa/MFAPanel.svelte#L251) ·
[MFAPanel.svelte:273–287](../../console/src/lib/features/identity/mfa/MFAPanel.svelte#L273-L287)

## Other observed risks

### A22 · Some grader names differ from their visible prompts

**[SC 2.5.3 Label in Name (A)](https://www.w3.org/TR/WCAG22/#label-in-name)**

With no other visible field label, clearing the second grader name showed “Grader name” while Chromium exposed “Grader 2 name”. The visible “Regex pattern” input was named “Grader 2 pattern”. The substring and rubric prompts also add text absent from the name. [W3C guidance on placeholders](https://www.w3.org/WAI/WCAG22/Understanding/label-in-name.html) makes this conditional on the placeholder serving as the visual label. Speech users may be unable to target these inputs using the visible words.

Use the persistent labels proposed in A07 and append row context after the complete label. Verify the computed names contain “Grader name” and “Regex pattern” in order, both before and after entry. See W3C technique [G208](https://www.w3.org/WAI/WCAG22/Techniques/general/G208).

[PromptEvalPanel.svelte:720–755](../../console/src/lib/features/agents/publications/PromptEvalPanel.svelte#L720-L755) ·
[InputField.svelte:55–62](../../console/src/lib/components/InputField.svelte#L55-L62)

### A23 · Cost-cell names omit the amounts

**[SC 1.3.1 Info and Relationships (A)](https://www.w3.org/TR/WCAG22/#info-and-relationships)**

In fixture-backed Chromium views of `/activity/tool-calls` and the remote fees on `/activity/tasks/[taskId]`, the computed row and cell names repeat “Observed cost and charge” and “Unresolved cost and charge”. Static text children still contain the numbers. Readers relying on the computed cell name may miss amounts, so verify speech with table navigation before declaring a failure.

Remove the two redundant cell labels in each table and use the existing column headers, as in [TaskDetailPage.svelte:116–129](../../console/src/lib/features/agents/activity/TaskDetailPage.svelte#L116-L129). Verify the screen reader conveys the correct header, amounts and applicable currency. See W3C technique [H63](https://www.w3.org/WAI/WCAG22/Techniques/html/H63).

[ToolCallsPage.svelte:282–291](../../console/src/lib/features/agents/activity/ToolCallsPage.svelte#L282-L291) ·
[ToolCallsPage.svelte:345–351](../../console/src/lib/features/agents/activity/ToolCallsPage.svelte#L345-L351) ·
[TaskDetailPage.svelte:86–104](../../console/src/lib/features/agents/activity/TaskDetailPage.svelte#L86-L104)

### A24 · Reordering a mapping can leave no focused control

**[SC 2.4.3 Focus Order (A)](https://www.w3.org/TR/WCAG22/#focus-order)**

Open **New issuer** on `/identity/workload`, add a second mapping, focus **Move up for rule 2** and press Enter. Chromium moved the rule into first place and disabled the focused button. Focus fell to the document body. The next Tab reached **Move down for rule 1**. That continuation is logical, so the transient loss of focus needs further testing with assistive technology before classifying it as a failure.

Keep focus with the moved rule, using its enabled direction button when necessary. Check Tab and Shift+Tab in both directions after moving a middle rule to either boundary. The prompt editors now pass the invoking control and a fallback during removal. Removing the second of two graders focused **Add grader** in Chromium. See W3C technique [G59](https://www.w3.org/WAI/WCAG22/Techniques/general/G59).

[WorkloadMappingEditor.svelte:201–208](../../console/src/lib/features/identity/workload-issuers/WorkloadMappingEditor.svelte#L201-L208) ·
[WorkloadMappingEditor.svelte:288–307](../../console/src/lib/features/identity/workload-issuers/WorkloadMappingEditor.svelte#L288-L307) ·
[PromptEvalPanel.svelte:281–287](../../console/src/lib/features/agents/publications/PromptEvalPanel.svelte#L281-L287) ·
[PromptEvalPanel.svelte:299–307](../../console/src/lib/features/agents/publications/PromptEvalPanel.svelte#L299-L307) ·
[PromptLabelSplitPanel.svelte:161–175](../../console/src/lib/features/agents/publications/PromptLabelSplitPanel.svelte#L161-L175)

### A29 · The stream window range appears only after rejection

**[SC 3.3.2 Labels or Instructions (A)](https://www.w3.org/TR/WCAG22/#labels-or-instructions)**

On `/settings/general` the “Guardrails.stream window bytes” textbox names the unit, but has no range hint. Its `aria-describedby` refers to an absent help element. Enter `128` and save. Replaying the server rejection in Chromium correctly marked the field invalid and exposed the allowed range, 256 to 1048576 bytes. The initial omission may force users to discover the bounds through trial and error. The missing reference alone does not establish a failure.

Add a specific setting label and persistent help, for example “Guardrail stream window” and “Enter a whole number from 256 to 1048576 bytes, for example 65536.” Reference only rendered help and error IDs. Verify the range is available before submission and remains available alongside the error. Test both bounds and the first invalid value on each side. See [W3C guidance on format instructions](https://www.w3.org/WAI/WCAG22/Understanding/labels-or-instructions.html) and technique [G89](https://www.w3.org/WAI/WCAG22/Techniques/general/G89).

[validation.ts:142–160](../../console/src/lib/features/settings/validation.ts#L142-L160) ·
[validation.ts:161–180](../../console/src/lib/features/settings/validation.ts#L161-L180) ·
[SettingsPage.svelte:183–192](../../console/src/lib/features/settings/SettingsPage.svelte#L183-L192) ·
[SettingsPage.svelte:270–280](../../console/src/lib/features/settings/SettingsPage.svelte#L270-L280) ·
[settings.go:107–111](../../internal/projects/settings/settings.go#L107-L111)

## Authentication checks

For [SC 1.3.5 Identify Input Purpose (AA)](https://www.w3.org/TR/WCAG22/#identify-input-purpose) and [SC 3.3.8 Accessible Authentication (Minimum) (AA)](https://www.w3.org/TR/WCAG22/#accessible-authentication-minimum), Chromium accepted pasted fixture values in the [email and password fields](../../console/src/lib/features/identity/login/LoginPage.svelte#L123-L141), [MFA and recovery-code field](../../console/src/lib/features/identity/mfa/MFAFlow.svelte#L151-L163) and [password-change fields](../../console/src/lib/features/identity/profile/LocalPasswordPanel.svelte#L62-L86). The inputs exposed `username`, `current-password`, `one-time-code` and `new-password` as appropriate. Source review also found autocomplete tokens in [owner setup](../../console/src/lib/features/identity/setup/OwnerSetup.svelte#L85-L136), [invitation acceptance](../../console/src/lib/features/identity/invitations/InvitationAcceptance.svelte#L157-L177) and [reauthentication](../../console/src/lib/features/identity/profile/ReauthenticateDialog.svelte#L68-L71). These checks do not cover every password manager or external identity provider.

## Resolved since the previous audit

| ID | WCAG 2.2 | Evidence and regression check |
| --- | --- | --- |
| A06 | [1.3.1 Info and Relationships (A)](https://www.w3.org/TR/WCAG22/#info-and-relationships) | On `/audit`, expand **View diff**. The [change table](../../console/src/lib/features/access/audit/AuditDiffView.svelte#L48-L72) now has row headings and [column headings](../../console/src/lib/components/QueryTable.svelte#L147-L155). Chromium exposed both at 320 and 1280 px. Check that navigating to a changed value gives the field and the correct Before or After heading. |
| A21 | [1.4.1 Use of Color (A)](https://www.w3.org/TR/WCAG22/#use-of-color) | Change the number `2` to the string `"2"` in an audit fixture. Though both values still print as 2, Chromium exposed “Changed” in the [new status column](../../console/src/lib/features/access/audit/AuditDiffView.svelte#L57-L71). Verify that [added, removed, changed and unchanged](../../console/src/lib/features/access/audit/AuditDiffView.svelte#L5-L10) remain distinguishable in grayscale. |
