# Access, identity, agents and administration

[Audit scope, priorities and coverage](accessibility.md)

## Level A and AA findings

### A01 · One keystroke permanently deletes an evaluation test case

**[SC 3.3.4 Error Prevention (Legal, Financial, Data) (AA)](https://www.w3.org/TR/WCAG22/#error-prevention-legal-financial-data)**

On `/agents/prompts`, open a saved prompt, expand a dataset’s test cases and press Enter on **Delete**. With fixture data in Chromium, the first keypress immediately sent the intercepted DELETE. The storage operation removes the entire saved record. There is no review, correction or undo. After deleting the second of two cases, focus moved directly to the first case’s Delete button, making a second accidental deletion particularly easy.

Use the existing confirmation pattern in [PublicationEditor.svelte:153–162](../../console/src/lib/features/agents/publications/PublicationEditor.svelte#L153-L162). Identify the dataset and test case, default to Cancel and restore focus to a safe adjacent control. Verify that Escape and Cancel send zero requests, and confirming once sends one request for the reviewed case.

[PromptEvalPanel.svelte:552–574](../../console/src/lib/features/agents/publications/PromptEvalPanel.svelte#L552-L574) ·
[PromptEvalPanel.svelte:216–239](../../console/src/lib/features/agents/publications/PromptEvalPanel.svelte#L216-L239) ·
[evalApi.ts:44–49](../../console/src/lib/features/agents/publications/evalApi.ts#L44-L49) ·
[storage.go:230–238](../../internal/evals/storage.go#L230-L238)

### A02 · Incorrect policy entries cannot be located from the error message

**[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)**

Two Chromium checks on the local installation returned a generic alert with no invalid control. In a project’s **Spending limits**, create two named limit templates, enter `-1` for the second weekly budget and save. The alert describes the decimal format but omits both template and period. In `/keys/new`, select all routes, add two pinned labels under **Attribution & Metadata**, enter `!!` for the second label, close the section and submit. The character rules appear outside the closed section with no mention of the offending field. This forces users to search multiple groups of similar inputs.

The validators lose the row, field or list when returning a single string.

- Limit templates and attribution budgets use [limitForm.ts:89–114](../../console/src/lib/features/budgets/limitForm.ts#L89-L114), [namedLimits.ts:74–85](../../console/src/lib/features/budgets/namedLimits.ts#L74-L85) and [attributionBudgetPolicy.ts:34–48](../../console/src/lib/features/access/projects/attributionBudgetPolicy.ts#L34-L48).
- End-user overrides, blocked hashes and attribution defaults share [policy.ts:33–46](../../console/src/lib/features/access/end-users/policy.ts#L33-L46) and [policy.ts:25–37](../../console/src/lib/features/access/attribution/policy.ts#L25-L37) between project and API-key editors.
- Project route groups have the same ambiguity for malformed names and duplicate member routes in [policy.ts:6–24](../../console/src/lib/features/access/route-groups/policy.ts#L6-L24) and [GroupFields.svelte:24–45](../../console/src/lib/features/access/route-groups/GroupFields.svelte#L24-L45).

Retain field and row identifiers using the pattern in [namedLimits.ts:49–71](../../console/src/lib/features/budgets/namedLimits.ts#L49-L71). Show each error beside its control with a programmatic description and include its row and field in the summary. Expand the relevant sections before focusing the first invalid input. Verify both examples identify row two by name or position and preserve the other rows.

[ProjectPolicyEditor.svelte:70–79](../../console/src/lib/features/access/projects/ProjectPolicyEditor.svelte#L70-L79) ·
[ProjectPolicyEditor.svelte:108–112](../../console/src/lib/features/access/projects/ProjectPolicyEditor.svelte#L108-L112) ·
[apiKeyPolicy.ts:284–299](../../console/src/lib/features/access/api-keys/apiKeyPolicy.ts#L284-L299) ·
[ApiKeyPolicyForm.svelte:340–344](../../console/src/lib/features/access/api-keys/ApiKeyPolicyForm.svelte#L340-L344)

### A03 · Settings push form controls off the right edge

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)**

At 320 CSS pixels in Chromium, `/settings/general` reached 355 px document width. The long outage policy option sets the minimum width of the control’s implicit grid track. On `/settings/configuration` the three nonwrapping import format options pushed the textarea and file controls out to 441 px. Users at high zoom must pan across ordinary form content while scrolling down.

Set the control track to `minmax(0, 1fr)`. Keep the full selected policy readable, for example with wrapping radio labels at narrow widths. Allow the format group to wrap, including in the **Route scope mode** group on new and existing keys, where a 252 px container holds 339 px of options ([ApiKeyPolicyForm.svelte:194–208](../../console/src/lib/features/access/api-keys/ApiKeyPolicyForm.svelte#L194-L208)). In browser-only tests, constraining the settings track and wrapping the format buttons restored each settings document to 320 px. Check that every choice remains visible and keyboard selectable without horizontal scrolling.

[SettingsPage.svelte:43–46](../../console/src/lib/features/settings/SettingsPage.svelte#L43-L46) ·
[SettingsPage.svelte:222–233](../../console/src/lib/features/settings/SettingsPage.svelte#L222-L233) ·
[SettingsPage.svelte:341–367](../../console/src/lib/features/settings/SettingsPage.svelte#L341-L367) ·
[ConfigurationPanel.svelte:399–426](../../console/src/lib/features/settings/configuration/ConfigurationPanel.svelte#L399-L426) ·
[SegmentedRadioGroup.svelte:58–76](../../console/src/lib/components/SegmentedRadioGroup.svelte#L58-L76)

### A04 · Guardrail drawers require horizontal scrolling inside the form

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)**

At 320 CSS pixels, select **New check** on `/guardrails/checks` and leave the default keyword type. The nested grids and blocked-word input expand a 304 px scroll area to 347 px, cutting into **Add** and **Save draft**. On `/guardrails/try`, the 18rem minimum track expands the same area to 323 px and clips the introductory text and right sides of fields. A page-width check alone misses both.

Use zero-minimum grid tracks for the keyword card and field group, let the chip input row shrink and cap the target grid minimum at `min(100%, 18rem)`. Temporary CSS in Chromium brought both scroll areas back to 304 px. Retest with multiple chips and selected targets, checking the drawer’s own scroll width and rightmost controls.

[GuardrailDefinitionDialog.svelte:278–315](../../console/src/lib/features/guardrails/GuardrailDefinitionDialog.svelte#L278-L315) ·
[GuardrailDefinitionDialog.svelte:557–581](../../console/src/lib/features/guardrails/GuardrailDefinitionDialog.svelte#L557-L581) ·
[GuardrailDefinitionDialog.svelte:620–629](../../console/src/lib/features/guardrails/GuardrailDefinitionDialog.svelte#L620-L629) ·
[GuardrailEvaluation.svelte:180–200](../../console/src/lib/features/guardrails/GuardrailEvaluation.svelte#L180-L200) ·
[GuardrailEvaluation.svelte:357–363](../../console/src/lib/features/guardrails/GuardrailEvaluation.svelte#L357-L363)

### A05 · A saved prompt makes the entire editor wider than the viewport

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)**

Open a saved prompt with published revisions on `/agents/prompts`. With three fixture revisions and a production split, Chromium measured 510 px document width at 320 px. The revision selector’s long options widen the nested grid tracks, pushing even the name field and sticky actions beyond the viewport. Hiding that selector in the inspector reduced the width to 323 px.

Constrain the editor and nested single-column stacks to `minmax(0, 1fr)`, allow the selection wrapper to shrink and provide wrapping revision details. Browser-only track overrides reduced the document to 320 px. Opening **Compare revisions** then exposed an independent 320 px minimum in a 220 px metadata grid. Capping that track at 100% restored the document width again ([PromptRevisionDiff.svelte:190–201](../../console/src/lib/features/agents/publications/PromptRevisionDiff.svelte#L190-L201), [PromptRevisionDiff.svelte:336–340](../../console/src/lib/features/agents/publications/PromptRevisionDiff.svelte#L336-L340)). Verify a user can review the selected version and reach every action without panning, including when a revision has both staging and production labels.

[PublicationEditor.svelte:166–178](../../console/src/lib/features/agents/publications/PublicationEditor.svelte#L166-L178) ·
[PublicationEditor.svelte:414–429](../../console/src/lib/features/agents/publications/PublicationEditor.svelte#L414-L429) ·
[PromptLabelSplitPanel.svelte:269–280](../../console/src/lib/features/agents/publications/PromptLabelSplitPanel.svelte#L269-L280) ·
[PromptLabelSplitPanel.svelte:427–436](../../console/src/lib/features/agents/publications/PromptLabelSplitPanel.svelte#L427-L436) ·
[surfaces.css:10–13](../../console/src/styles/surfaces.css#L10-L13) ·
[surfaces.css:59–65](../../console/src/styles/surfaces.css#L59-L65)

### A06 · Audit comparisons lose row and column relationships

**[SC 1.3.1 Info and Relationships (A)](https://www.w3.org/TR/WCAG22/#info-and-relationships)**

Expand **View diff** on `/audit`. Desktop CSS presents a three-column grid of field names and before/after values. The headings are generic divs and the repeated side labels have `display: none`. Chromium exposed the fixture as one region containing “Field Before After cost 100 200 name A B” with no header associations. At narrow widths the repeated labels reappear. A screen reader user moving through a multiline change can lose which value is old and which is new.

Use a table with column headings for Before and After and row headings for each field, or labelled groups with explicit before/after text at every breakpoint. Verify that navigating directly to either value supplies both the field name and side.

[AuditPage.svelte:291–314](../../console/src/lib/features/access/audit/AuditPage.svelte#L291-L314) ·
[AuditDiffView.svelte:43–65](../../console/src/lib/features/access/audit/AuditDiffView.svelte#L43-L65) ·
[AuditDiffView.svelte:81–112](../../console/src/lib/features/access/audit/AuditDiffView.svelte#L81-L112) ·
[AuditDiffView.svelte:132–185](../../console/src/lib/features/access/audit/AuditDiffView.svelte#L132-L185)

### A07 · Grader and claim-match inputs depend on disappearing examples

**[SC 3.3.2 Labels or Instructions (A)](https://www.w3.org/TR/WCAG22/#labels-or-instructions)**

Add a Regex grader in the evaluation runner on `/agents/prompts` or add a claim match on `/identity/workload`. In Chromium, the grader name and pattern have accessible names, but the only visible prompts are placeholders. Once filled, two adjacent strings are hard to distinguish. Claim pointer and expected value use screen-reader-only labels and examples such as `/repository` and `example/repository`. The group heading “Claim matches” does not explain each entry, especially when the fields stack ([WorkloadMappingEditor.svelte:573–577](../../console/src/lib/features/identity/workload-issuers/WorkloadMappingEditor.svelte#L573-L577)).

Show persistent labels, including the grader type and type-specific argument. Keep examples and defaults as associated hints. Check filled, cleared and prepopulated rows at wide and narrow widths. Someone using magnification should be able to identify the input purpose without deleting the value.

[PromptEvalPanel.svelte:615–659](../../console/src/lib/features/agents/publications/PromptEvalPanel.svelte#L615-L659) ·
[FormField.svelte:85–98](../../console/src/lib/components/FormField.svelte#L85-L98) ·
[InputField.svelte:55–62](../../console/src/lib/components/InputField.svelte#L55-L62) ·
[TextareaField.svelte:29–31](../../console/src/lib/components/TextareaField.svelte#L29-L31) ·
[WorkloadMappingEditor.svelte:346–381](../../console/src/lib/features/identity/workload-issuers/WorkloadMappingEditor.svelte#L346-L381)

### A08 · Save conflicts appear as passive notes

**[SC 4.1.3 Status Messages (AA)](https://www.w3.org/TR/WCAG22/#status-messages)**

In Chromium, simulate an HTTP 412 version conflict when saving a setting or an HTTP 422 incompatible-variable response when saving a prompt traffic split. Both handlers replace the normal error with a warning callout whose role is `note`. Neither failure reaches a live region. Focus stayed on Save in settings. In the split editor, Save became disabled and Tab skipped the newly required acknowledgement. Users can miss why the save failed or which action enables retry.

Expose the failure text through an alert or the existing `live` option, identify the affected setting or split and associate the acknowledgement with its explanation. Keep interactive recovery controls outside the announcement. Verify that the failure and recovery instruction are conveyed once and that the keyboard can reach Reload or the acknowledgement.

[Callout.svelte:18–32](../../console/src/lib/components/Callout.svelte#L18-L32) ·
[SettingsPage.svelte:121–132](../../console/src/lib/features/settings/SettingsPage.svelte#L121-L132) ·
[SettingsPage.svelte:147–155](../../console/src/lib/features/settings/SettingsPage.svelte#L147-L155) ·
[PromptLabelSplitPanel.svelte:212–222](../../console/src/lib/features/agents/publications/PromptLabelSplitPanel.svelte#L212-L222) ·
[PromptLabelSplitPanel.svelte:371–400](../../console/src/lib/features/agents/publications/PromptLabelSplitPanel.svelte#L371-L400)

### A09 · Filtered lists give no accessible no-results message

**[SC 4.1.3 Status Messages (AA)](https://www.w3.org/TR/WCAG22/#status-messages)**

Filter **Runs**, **Agent-to-agent tasks** or **Investigations** to a project with no records. With fixture rows in Chromium, focus stayed on Filter and the only populated live text after loading was “Page 1”. The new “No … in this view” heading was outside a live region. Changing the prompt metrics time window has the same gap for “No live traffic recorded”. Users listening for results have no way to distinguish completion with zero matches from a pending request without searching the page.

Pass the applied filter state or an explicit result message into [QueryTable.svelte:120–137](../../console/src/lib/components/QueryTable.svelte#L120-L137) and [QueryTable.svelte:185–204](../../console/src/lib/components/QueryTable.svelte#L185-L204) as demonstrated by [ToolCallsPage.svelte:65–74](../../console/src/lib/features/agents/activity/ToolCallsPage.svelte#L65-L74). Verify that applying and clearing filters produces a single settled count or no-results message, excluding stale rows.

[ProjectFilter.svelte:23–38](../../console/src/lib/features/agents/ProjectFilter.svelte#L23-L38) ·
[RunsPage.svelte:21–36](../../console/src/lib/features/agents/activity/RunsPage.svelte#L21-L36) ·
[TasksPage.svelte:18–34](../../console/src/lib/features/agents/activity/TasksPage.svelte#L18-L34) ·
[InvestigationsPage.svelte:29–52](../../console/src/lib/features/agents/investigations/InvestigationsPage.svelte#L29-L52) ·
[PromptRevisionMetrics.svelte:95–103](../../console/src/lib/features/agents/publications/PromptRevisionMetrics.svelte#L95-L103) ·
[PromptRevisionMetrics.svelte:120–132](../../console/src/lib/features/agents/publications/PromptRevisionMetrics.svelte#L120-L132)

### A10 · Guardrail preview announces the count but omits conflicts

**[SC 4.1.3 Status Messages (AA)](https://www.w3.org/TR/WCAG22/#status-messages)**

Run **Preview guardrails** on `/guardrails/preview` with a stale serving release and an incompatible chain. With an intercepted response, Chromium exposed “Preview complete. Serving release 42 with 1 guardrail.” as the only live text. The stale-release and conflict messages were notes. The partial-visibility branch also omits the limitation from the announcement. A count alone can sound like a complete, current result.

Include stale status, limited visibility and the applicable compatibility outcome in the existing atomic summary. Check stale, partial, incompatible and compatible responses individually. Each summary should reflect the visible result without reading out the table.

[GuardrailPreview.svelte:188–194](../../console/src/lib/features/guardrails/GuardrailPreview.svelte#L188-L194) ·
[GuardrailPreview.svelte:280–307](../../console/src/lib/features/guardrails/GuardrailPreview.svelte#L280-L307) ·
[Callout.svelte:18–32](../../console/src/lib/components/Callout.svelte#L18-L32)

### A11 · Agent checks stop announcing before the result

**[SC 4.1.3 Status Messages (AA)](https://www.w3.org/TR/WCAG22/#status-messages)**

In Chromium with fixture data, choose a consumer key with no eligible agents, preview a matching live MCP catalog, or compare identical prompt versions. Each produces a short outcome in an ordinary paragraph. In the catalog review, even though “Contacting the MCP server” has status semantics, the match message has none. Screen reader users must search for the outcome after the action.

The API-key connection helper also ends its search with a plain “No compatible route” paragraph when an example is unavailable ([ApiKeyConnectSection.svelte:31–40](../../console/src/lib/features/access/api-keys/ApiKeyConnectSection.svelte#L31-L40), [ApiKeySecretDialog.svelte:167–175](../../console/src/lib/features/access/api-keys/ApiKeySecretDialog.svelte#L167-L175)). Test that transition with a delayed empty catalog.

Use a persistent status element such as [StatusAnnouncer.svelte:19–45](../../console/src/lib/components/StatusAnnouncer.svelte#L19-L45) for each short message. Check that the zero-agent, matching-catalog and no-differences outcomes are announced once on completion, including when the check is repeated, without moving focus or announcing full comparison contents.

[DelegationConsent.svelte:244–260](../../console/src/lib/features/agents/grants/DelegationConsent.svelte#L244-L260) ·
[DelegationConsent.svelte:311–315](../../console/src/lib/features/agents/grants/DelegationConsent.svelte#L311-L315) ·
[MCPCatalogReview.svelte:59–77](../../console/src/lib/features/agents/servers/MCPCatalogReview.svelte#L59-L77) ·
[PromptRevisionDiff.svelte:106–134](../../console/src/lib/features/agents/publications/PromptRevisionDiff.svelte#L106-L134)

### A12 · Bulk selection totals are silent

**[SC 4.1.3 Status Messages (AA)](https://www.w3.org/TR/WCAG22/#status-messages)**

Use Space on the select-all checkbox in `/keys` or `/members/people`. Chromium showed “1 selected” with the local key and “2 selected” with fixture members. Both totals are plain strong text inside a conditionally mounted region. The checkbox state is exposed, but its aggregate result is absent from the live text. A user preparing to revoke keys or deactivate members can miss how many records will be affected.

Keep a dedicated atomic status mounted outside each conditional toolbar and update it with the count and entity type. Verify one announcement after select-all, individual changes and clearing selection. Keep the toolbar controls outside that status.

[ApiKeyInventory.svelte:490–501](../../console/src/lib/features/access/api-keys/ApiKeyInventory.svelte#L490-L501) ·
[MembersPanel.svelte:210–232](../../console/src/lib/features/identity/users/MembersPanel.svelte#L210-L232) ·
[BulkActionBar.svelte:12–19](../../console/src/lib/components/BulkActionBar.svelte#L12-L19)

### A13 · Blank notification edits leave Save enabled and silently fail

**[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)** · **[SC 3.3.3 Error Suggestion (AA)](https://www.w3.org/TR/WCAG22/#error-suggestion)**

Edit an existing resource on `/notifications/destinations` or `/notifications/rules`, replace its name with spaces and press Save. With fixture rows, Chromium remained on Save with no request, invalid field or explanatory text. These button handlers detect the missing values and return before validation. A cleared destination URL follows the same path. Users cannot tell whether their changes were recorded.

Keep permission and pending checks separate. Put the trimmed required-value checks into the validators already connected to each row. Give the offending control an explicit message such as “Enter a destination name” and use the existing first-error focus path. Verify each empty and whitespace-only case, then correct it and confirm one save is attempted.

[NotificationDestinations.svelte:75–81](../../console/src/lib/features/notifications/NotificationDestinations.svelte#L75-L81) ·
[NotificationDestinations.svelte:171–192](../../console/src/lib/features/notifications/NotificationDestinations.svelte#L171-L192) ·
[NotificationDestinations.svelte:245–255](../../console/src/lib/features/notifications/NotificationDestinations.svelte#L245-L255) ·
[NotificationRules.svelte:177–184](../../console/src/lib/features/notifications/NotificationRules.svelte#L177-L184) ·
[NotificationRuleEditRow.svelte:40–43](../../console/src/lib/features/notifications/NotificationRuleEditRow.svelte#L40-L43) ·
[NotificationRuleEditRow.svelte:89–104](../../console/src/lib/features/notifications/NotificationRuleEditRow.svelte#L89-L104)

### A14 · Incomplete numbers silently become absent limits and filters

**[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)** · **[SC 3.3.3 Error Suggestion (AA)](https://www.w3.org/TR/WCAG22/#error-suggestion)**

On `/keys/new`, supply a name, select all routes and type `12e` into Requests per minute. Chromium sets `validity.badInput` and reports an empty DOM value. The form bypasses native submission checks, so the application interprets the malformed number as an intentional blank. Intercepted requests showed nulls for requests, tokens and concurrency and a null workflow policy when all four integer limits were incomplete. A user can submit fewer safeguards than intended without any field error. See [apiKeyPolicy.ts:112–115](../../console/src/lib/features/access/api-keys/apiKeyPolicy.ts#L112-L115), [apiKeyPolicy.ts:143–146](../../console/src/lib/features/access/api-keys/apiKeyPolicy.ts#L143-L146) and [apiKeyPolicy.ts:225–249](../../console/src/lib/features/access/api-keys/apiKeyPolicy.ts#L225-L249).

On `/investigations/new` the same test on minimum and maximum duration sent an empty filters object. The form checks incomplete dates only, then treats empty numbers as optional in [InvestigationNewPage.svelte:119–141](../../console/src/lib/features/agents/investigations/InvestigationNewPage.svelte#L119-L141), [InvestigationNewPage.svelte:161–196](../../console/src/lib/features/agents/investigations/InvestigationNewPage.svelte#L161-L196) and [investigationDraft.ts:34–43](../../console/src/lib/features/agents/investigations/investigationDraft.ts#L34-L43).

On `/routes/new`, use two targets, transformed fidelity and Gateway execution. Expand Target options and Failover, enable a retry rule and add a selector with a target route. Chromium sent the following values for incomplete fields in the intercepted request. These observations stop at submission.

- Null workflow limits, request size and retry values came from [RouteToolExecutionEditor.svelte:58–67](../../console/src/lib/features/routes/drafts/RouteToolExecutionEditor.svelte#L58-L67), [RouteResilienceEditor.svelte:186–201](../../console/src/lib/features/routes/drafts/RouteResilienceEditor.svelte#L186-L201), [RouteResilienceEditor.svelte:268–295](../../console/src/lib/features/routes/drafts/RouteResilienceEditor.svelte#L268-L295) and [routeDraftInput.ts:26–48](../../console/src/lib/features/routes/drafts/routeDraftInput.ts#L26-L48).
- Zero overall deadline, maximum attempts, weight and attempt timeout, plus a null shadow sample, came from [RouteDraftEditor.svelte:129–155](../../console/src/lib/features/routes/drafts/RouteDraftEditor.svelte#L129-L155), [RouteTargets.svelte:144–164](../../console/src/lib/features/routes/drafts/RouteTargets.svelte#L144-L164), [RouteTargets.svelte:175–190](../../console/src/lib/features/routes/drafts/RouteTargets.svelte#L175-L190) and [routeDraftInput.ts:8–12](../../console/src/lib/features/routes/drafts/routeDraftInput.ts#L8-L12), [routeDraftInput.ts:51–58](../../console/src/lib/features/routes/drafts/routeDraftInput.ts#L51-L58).
- Selector token bounds disappeared from the conditions in [RouteResilienceEditor.svelte:373–392](../../console/src/lib/features/routes/drafts/RouteResilienceEditor.svelte#L373-L392) and [routeSelectors.ts:118–125](../../console/src/lib/features/routes/drafts/routeSelectors.ts#L118-L125).

On `/settings/routing`, open **More routing options**. Enter 40 for preferred maximum latency and 20 for preferred minimum throughput. Replace them with `12e` and `-9`, respectively. Chromium showed no error and the intercepted policy PUT omitted both preferences. [RoutingPreferencesForm.svelte:38–44](../../console/src/lib/features/routes/routing/RoutingPreferencesForm.svelte#L38-L44) and [71–74](../../console/src/lib/features/routes/routing/RoutingPreferencesForm.svelte#L71-L74) delete a preference for both blank and invalid input. See the [performance fields](../../console/src/lib/features/routes/routing/RoutingPreferencesForm.svelte#L162-L188), [policy serialization](../../console/src/lib/features/routes/routing/RoutingPolicyEditor.svelte#L196-L219) and [form validation mode](../../console/src/lib/features/routes/routing/RoutingPolicyEditor.svelte#L266-L282).

Retain raw numeric input until validation. Check `validity.badInput`, range and integer constraints before dropping a value or serializing it. Identify the field and explain the accepted numeric range and format. Test incomplete, deliberately cleared and valid values separately. Only valid values and intentional clears of optional fields should reach the API.

[ApiKeyPolicyForm.svelte:135–139](../../console/src/lib/features/access/api-keys/ApiKeyPolicyForm.svelte#L135-L139) ·
[ApiKeyPolicyForm.svelte:170–172](../../console/src/lib/features/access/api-keys/ApiKeyPolicyForm.svelte#L170-L172) ·
[ApiKeyRateFields.svelte:31–61](../../console/src/lib/features/access/api-keys/ApiKeyRateFields.svelte#L31-L61) ·
[ApiKeyRateFields.svelte:161–166](../../console/src/lib/features/access/api-keys/ApiKeyRateFields.svelte#L161-L166) ·
[RunLimits.svelte:13–39](../../console/src/lib/features/budgets/RunLimits.svelte#L13-L39)

### A15 · Investigation errors direct users to the wrong filter

**[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)** · **[SC 3.3.3 Error Suggestion (AA)](https://www.w3.org/TR/WCAG22/#error-suggestion)**

On `/investigations/new`, select a project, enter a summary and set Run ID to `bogus`. The server rejects a malformed UUID under the generic `filters` key. Replaying that HTTP 422 response in Chromium marked and focused **From**, while **Run ID** had no error. The message listed five filter categories without giving the expected UUID format. Separately, leaving only **To** partially filled produced “Finish or clear the date and time fields” without identifying either date ([InvestigationNewPage.svelte:123–127](../../console/src/lib/features/agents/investigations/InvestigationNewPage.svelte#L123-L127), [dateInput.ts:3–7](../../console/src/lib/editing/dateInput.ts#L3-L7)).

Validate the run identifier before submission and return field-specific errors from the API. Put genuinely group-wide messages on the filter group. Associate incomplete dates with the actual invalid input. Verify malformed Run ID and partial To each identify and focus only that field, with a usable correction.

[investigationDraft.ts:20–24](../../console/src/lib/features/agents/investigations/investigationDraft.ts#L20-L24) ·
[investigationDraft.ts:64–86](../../console/src/lib/features/agents/investigations/investigationDraft.ts#L64-L86) ·
[InvestigationNewPage.svelte:145–155](../../console/src/lib/features/agents/investigations/InvestigationNewPage.svelte#L145-L155) ·
[InvestigationNewPage.svelte:175–179](../../console/src/lib/features/agents/investigations/InvestigationNewPage.svelte#L175-L179) ·
[api.go:67–73](../../internal/agents/investigations/api.go#L67-L73) ·
[api.go:85–95](../../internal/agents/investigations/api.go#L85-L95)

### A16 · One password error marks all three fields invalid

**[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)** · **[SC 1.3.1 Info and Relationships (A)](https://www.w3.org/TR/WCAG22/#info-and-relationships)**

On `/settings/profile`, enter a current password and matching five-character new passwords, then press **Change password**. Chromium exposed all three controls as invalid, each described by “Use at least 12 characters.” Leaving the current password blank produced a clear request for the current password, but the UI also associated that message with both new-password controls. A screen reader user receives contradictory correction instructions while moving between fields.

Preserve the field identity from the password policy, attach the length error to New password and the mismatch error to confirmation, and reserve the form summary for failures affecting the whole operation. Verify each error independently and ensure unrelated inputs keep their normal descriptions.

[validation.ts:11–23](../../console/src/lib/features/identity/profile/validation.ts#L11-L23) ·
[ProfilePage.svelte:234–246](../../console/src/lib/features/identity/profile/ProfilePage.svelte#L234-L246) ·
[LocalPasswordPanel.svelte:62–86](../../console/src/lib/features/identity/profile/LocalPasswordPanel.svelte#L62-L86) ·
[FormField.svelte:51–64](../../console/src/lib/components/FormField.svelte#L51-L64)

### A17 · The notification silence form spans the entire data table

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)**

Edit a project-scoped route latency rule with a webhook destination at 320 CSS pixels. Chromium measured a 627 px silence editor inside a 286 px table viewport with fixture data. The help sentence alone occupied 395 px on one line and the form measured 603 px. Reading the instruction and using the dates requires panning inside a single cell. The [W3C’s reflow guidance](https://www.w3.org/WAI/WCAG22/Understanding/reflow.html) distinguishes a data table from the ordinary content of its cells.

Move the editor outside the scrolling table or size a sticky wrapper to the table viewport using the pattern in [AuditPage.svelte:345–355](../../console/src/lib/features/access/audit/AuditPage.svelte#L345-L355), accounting for cell padding. A browser-only wrapper reduced the help block and form to 230 px each. Verify that both dates, help, errors and Schedule silence remain readable at either end of the table’s horizontal scroll.

[NotificationRules.svelte:353–370](../../console/src/lib/features/notifications/NotificationRules.svelte#L353-L370) ·
[RuleSilenceEditor.svelte:96–100](../../console/src/lib/features/notifications/RuleSilenceEditor.svelte#L96-L100) ·
[RuleSilenceEditor.svelte:118–166](../../console/src/lib/features/notifications/RuleSilenceEditor.svelte#L118-L166) ·
[tables.css:1–16](../../console/src/styles/tables.css#L1-L16)

### A18 · Repeated policy fields lack their row context

**[SC 1.3.1 Info and Relationships (A)](https://www.w3.org/TR/WCAG22/#info-and-relationships)**

Add two limit templates in project **Spending limits**. Chromium exposed one group containing repeated sets of “Weekly budget”, “Monthly budget” and “Remove template” controls. Borders separate rows visually, but the row name and membership are unavailable when navigating between controls. The same component renders per-route and per-model limits in [ApiKeyPolicyForm.svelte:305–324](../../console/src/lib/features/access/api-keys/ApiKeyPolicyForm.svelte#L305-L324).

Other visual rows repeat controls inside generic containers. Check threshold alerts ([InlineThresholdAlerts.svelte:139–172](../../console/src/lib/features/budgets/InlineThresholdAlerts.svelte#L139-L172), [InlineThresholdAlerts.svelte:189–226](../../console/src/lib/features/budgets/InlineThresholdAlerts.svelte#L189-L226)), attribution budgets ([AttributionBudgetFields.svelte:22–43](../../console/src/lib/features/access/projects/AttributionBudgetFields.svelte#L22-L43)), route groups ([GroupFields.svelte:24–48](../../console/src/lib/features/access/route-groups/GroupFields.svelte#L24-L48)), pinned labels ([AttributionFields.svelte:29–43](../../console/src/lib/features/access/attribution/AttributionFields.svelte#L29-L43)), SCIM memberships ([ScimPage.svelte:148–167](../../console/src/lib/features/identity/scim/ScimPage.svelte#L148-L167)) and regex rules ([GuardrailDefinitionDialog.svelte:335–385](../../console/src/lib/features/guardrails/GuardrailDefinitionDialog.svelte#L335-L385)).

Use a fieldset and legend or a named group for each row. Include its stable name or position. Add that context to bare removal controls and preserve the contextual names already provided by the attribution, route group and SCIM editors. Follow [PublicationPromptFields.svelte:30–48](../../console/src/lib/features/agents/publications/PublicationPromptFields.svelte#L30-L48). Verify that moving directly between corresponding fields distinguishes the two rows before and after removal.

[NamedLimitFields.svelte:45–51](../../console/src/lib/features/budgets/NamedLimitFields.svelte#L45-L51) ·
[NamedLimitFields.svelte:84–109](../../console/src/lib/features/budgets/NamedLimitFields.svelte#L84-L109) ·
[NamedLimitFields.svelte:128–134](../../console/src/lib/features/budgets/NamedLimitFields.svelte#L128-L134) ·
[LimitFields.svelte:23–37](../../console/src/lib/features/budgets/LimitFields.svelte#L23-L37)

### A19 · A rejected workload issuer locks the fields and drops the field name

**[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)**

Under **New issuer** on `/identity/workload`, use a valid Issuer URL and enter `bad` for JWKS URL. Replaying the server’s `jwks_url` validation response in Chromium focused the instruction to use an absolute HTTP or HTTPS URL. Both URL fields were disabled, neither was marked invalid, and Retry save would resubmit the same locked values. A user must guess which URL failed and reopen the editor to change it. The same loss of field identity affects indexed mapping failures ([config.go:92–108](../../internal/identity/workload/config.go#L92-L108)).

Preserve the draft and release the lock on a definitive validation rejection. Map field names and mapping indices to visible messages in [IssuerFields.svelte:23–37](../../console/src/lib/features/identity/workload-issuers/IssuerFields.svelte#L23-L37) and [WorkloadMappingEditor.svelte:291–324](../../console/src/lib/features/identity/workload-issuers/WorkloadMappingEditor.svelte#L291-L324). Retain safe retry behavior for ambiguous network failures. Verify that correcting only the flagged field succeeds without re-entering the rest.

[issuerDraft.ts:48–65](../../console/src/lib/features/identity/workload-issuers/issuerDraft.ts#L48-L65) ·
[WorkloadIssuersPage.svelte:48–75](../../console/src/lib/features/identity/workload-issuers/WorkloadIssuersPage.svelte#L48-L75) ·
[WorkloadIssuersPage.svelte:166–186](../../console/src/lib/features/identity/workload-issuers/WorkloadIssuersPage.svelte#L166-L186) ·
[config.go:73–77](../../internal/identity/workload/config.go#L73-L77) ·
[httpkit.go:53–57](../../internal/access/httpkit/httpkit.go#L53-L57)

### A20 · Notification thresholds omit the expected scale and discard correction advice

**[SC 3.3.2 Labels or Instructions (A)](https://www.w3.org/TR/WCAG22/#labels-or-instructions)** · **[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)** · **[SC 3.3.3 Error Suggestion (AA)](https://www.w3.org/TR/WCAG22/#error-suggestion)**

Create a **Provider error rate** rule at `/notifications/rules` and enter `5` intending five percent. The fields say “Default” and omit the fractional scale. Client validation skips decimal fields. The server detects a threshold above one and replaces its specific reason with “The rule configuration is invalid for its event.” Replaying that response in Chromium focused the generic error, leaving all configuration fields unmarked. The same parser also knows when a recovery threshold is too high.

Add an explicit example such as “Enter 0.05 for 5%” and explain the recovery bound. Preserve the offending field and safe correction text across the API and both editors. Verify that entering 5 identifies the error-rate field, 0.05 works with a lower recovery threshold, and an equal recovery threshold identifies the recovery field.

[NotificationRuleDialog.svelte:134–143](../../console/src/lib/features/notifications/NotificationRuleDialog.svelte#L134-L143) ·
[NotificationRuleEditRow.svelte:47–61](../../console/src/lib/features/notifications/NotificationRuleEditRow.svelte#L47-L61) ·
[ruleDraft.ts:59–68](../../console/src/lib/features/notifications/ruleDraft.ts#L59-L68) ·
[ruleDraft.ts:224–244](../../console/src/lib/features/notifications/ruleDraft.ts#L224-L244) ·
[configuration.go:269–273](../../internal/notifications/configuration.go#L269-L273) ·
[configuration.go:292–307](../../internal/notifications/configuration.go#L292-L307) ·
[rules.go:104–107](../../internal/notifications/admin/rules.go#L104-L107)

### I01 · The MFA method picker is blank while verification uses a recovery code

**[SC 4.1.2 Name, Role, Value (A)](https://www.w3.org/TR/WCAG22/#name-role-value)**

Open a sign-in challenge with recovery codes and a security key available, without an authenticator app. The server can return these two methods in that order. With this fixture, Chromium, Firefox and WebKit exposed **Verification method** with an empty value and no selected option (`selectedIndex === -1`). The picker binds to `totp` while the verification logic falls back to the first available method. Chromium’s intercepted request submitted `recovery`. A user checking the picker cannot determine that verification will use a single-use code.

Initialize the picker from the available methods and use the same state for the selected option, input and submission. Verify that the accessible value and submitted method agree on opening, after switching methods and after a failed attempt.

[state.go:200–215](../../internal/identity/mfa/state.go#L200-L215) ·
[state.go:237–249](../../internal/identity/mfa/state.go#L237-L249) ·
[MFAFlow.svelte:44–52](../../console/src/lib/features/identity/mfa/MFAFlow.svelte#L44-L52) ·
[MFAFlow.svelte:81–84](../../console/src/lib/features/identity/mfa/MFAFlow.svelte#L81-L84) ·
[MFAFlow.svelte:137–165](../../console/src/lib/features/identity/mfa/MFAFlow.svelte#L137-L165)

### I02 · MFA can open with keyboard focus outside the visible dialog content

**[SC 2.4.7 Focus Visible (AA)](https://www.w3.org/TR/WCAG22/#focus-visible)**

In WebKit at 320 × 256 CSS px, visit `/login?reason=expired`, submit the empty form once, then fill both fields, Tab to **Sign in** and press Enter. With an authenticator-app and recovery-code challenge fixture, the focused code input matched `:focus-visible` but sat at y=283–327. The dialog’s scrollable content was visible only at y=157–243. The user had to type or scroll to find focus. The field was visible in Chromium and Firefox.

After the modal has laid out, reveal the autofocus target inside its scroll container. Calling `scrollIntoView({ block: 'nearest' })` in WebKit brought the input to y=199–243. Reserve space for the outline too. Check the initial ring before typing, including after a failed submission.

[LoginPage.svelte:104–144](../../console/src/lib/features/identity/login/LoginPage.svelte#L104-L144) ·
[MFAFlow.svelte:137–163](../../console/src/lib/features/identity/mfa/MFAFlow.svelte#L137-L163) ·
[Dialog.svelte:48–54](../../console/src/lib/components/Dialog.svelte#L48-L54) ·
[Dialog.svelte:275–281](../../console/src/lib/components/Dialog.svelte#L275-L281)

### I03 · Replacing recovery codes sends keyboard users back to navigation

**[SC 2.4.3 Focus Order (A)](https://www.w3.org/TR/WCAG22/#focus-order)**

On `/settings/profile`, choose **Replace recovery codes**, confirm and complete MFA. With simulated challenge and replacement responses in Chromium, Firefox and WebKit, focus fell to the document body. The next in-page Tab stop was **Skip to main content**. The codes appear in a new field beside the disabled opener with no focus handoff. Users can miss the replacement codes and leave the page after the old codes have stopped working.

After rendering the result, focus a short heading before the readonly field, with a non-secret instruction to save the new codes. Return focus to **Replace recovery codes** after acknowledgement. Verify that keyboard users reach the field and acknowledgement in sequence without traversing navigation, and keep codes out of live announcements.

[MFAPanel.svelte:60–63](../../console/src/lib/features/identity/mfa/MFAPanel.svelte#L60-L63) ·
[MFAPanel.svelte:143–161](../../console/src/lib/features/identity/mfa/MFAPanel.svelte#L143-L161) ·
[MFAPanel.svelte:205–223](../../console/src/lib/features/identity/mfa/MFAPanel.svelte#L205-L223) ·
[MFAConfirmationHost.svelte:19–33](../../console/src/lib/features/identity/mfa/MFAConfirmationHost.svelte#L19-L33) ·
[Dialog.svelte:48–58](../../console/src/lib/components/Dialog.svelte#L48-L58)

### I04 · A long authenticator name pushes profile controls offscreen

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)**

At 320 CSS px, open `/settings/profile` with a factor named `MFA-` followed by 60 lowercase x characters. The form permits 100 characters. This fixture produced document widths of 514 px in Chromium, 525 px in Firefox and 524 px in WebKit. The name appears in both the list and the Remove button, requiring horizontal panning within the profile.

Allow long words to break in the authenticator row and button. A temporary `overflow-wrap: anywhere` on the MFA section restored 320 px document width in all three engines. Retest the longest permitted name and ensure its full text and Remove action remain readable.

[manage.go:147](../../internal/identity/mfa/manage.go#L147) ·
[MFAPanel.svelte:182–200](../../console/src/lib/features/identity/mfa/MFAPanel.svelte#L182-L200) ·
[MFAPanel.svelte:251](../../console/src/lib/features/identity/mfa/MFAPanel.svelte#L251) ·
[MFAPanel.svelte:273–287](../../console/src/lib/features/identity/mfa/MFAPanel.svelte#L273-L287)

## Other observed risks

### A21 · Audit changes can look identical without color

**[SC 1.4.1 Use of Color (A)](https://www.w3.org/TR/WCAG22/#use-of-color)**

For audit values whose JSON types can change, a number `2` becoming the string `"2"` produces a changed row with two identical visible values in Chromium using a synthetic event. Only the tinted backgrounds distinguish this from an unchanged row. The same ambiguity applies to null and the literal string `"null"`. A reviewer with reduced color perception can miss the change.

Preserve type information when formatting strings and render a visible change label from `entry.status`. Check that the two values and the change remain distinguishable in grayscale. This case depends on the audit payload containing different types.

[AuditDiffView.svelte:13–18](../../console/src/lib/features/access/audit/AuditDiffView.svelte#L13-L18) ·
[AuditDiffView.svelte:24–38](../../console/src/lib/features/access/audit/AuditDiffView.svelte#L24-L38) ·
[AuditDiffView.svelte:51–63](../../console/src/lib/features/access/audit/AuditDiffView.svelte#L51-L63) ·
[AuditDiffView.svelte:122–130](../../console/src/lib/features/access/audit/AuditDiffView.svelte#L122-L130)

### A22 · Some grader names differ from their visible prompts

**[SC 2.5.3 Label in Name (A)](https://www.w3.org/TR/WCAG22/#label-in-name)**

With no other visible field label, clearing the second grader name showed “Grader name” while Chromium exposed “Grader 2 name”. The visible “Regex pattern” input was named “Grader 2 pattern”. The substring and rubric prompts also add text absent from the name. [W3C guidance on placeholders](https://www.w3.org/WAI/WCAG22/Understanding/label-in-name.html) makes this conditional on the placeholder serving as the visual label. Speech users may be unable to target these inputs using the visible words.

Use the persistent labels proposed in A07 and append row context after the complete label. Verify the computed names contain “Grader name” and “Regex pattern” in order, both before and after entry.

[PromptEvalPanel.svelte:622–657](../../console/src/lib/features/agents/publications/PromptEvalPanel.svelte#L622-L657) ·
[InputField.svelte:55–62](../../console/src/lib/components/InputField.svelte#L55-L62)

### A23 · Cost-cell names omit the amounts

**[SC 1.3.1 Info and Relationships (A)](https://www.w3.org/TR/WCAG22/#info-and-relationships)**

In fixture-backed Chromium views of `/activity/tool-calls` and the remote fees on `/activity/tasks/[taskId]`, the computed row and cell names repeat “Observed cost and charge” and “Unresolved cost and charge”. Static text children still contain the numbers. Readers relying on the computed cell name may miss amounts, so verify speech with table navigation before declaring a failure.

Remove the two redundant cell labels in each table and use the existing column headers, as in [TaskDetailPage.svelte:116–129](../../console/src/lib/features/agents/activity/TaskDetailPage.svelte#L116-L129). Verify the screen reader conveys the correct header, amounts and applicable currency.

[ToolCallsPage.svelte:75–81](../../console/src/lib/features/agents/activity/ToolCallsPage.svelte#L75-L81) ·
[ToolCallsPage.svelte:124–130](../../console/src/lib/features/agents/activity/ToolCallsPage.svelte#L124-L130) ·
[TaskDetailPage.svelte:86–104](../../console/src/lib/features/agents/activity/TaskDetailPage.svelte#L86-L104)

### A24 · Row removal and reordering can leave no focused control

**[SC 2.4.3 Focus Order (A)](https://www.w3.org/TR/WCAG22/#focus-order)**

With a saved prompt fixture, remove the second of two graders or split targets, or delete the last test case. In Chromium focus fell to the body. The next Tab reached Retire publication when the run button was disabled, Save production split, or Target revision, respectively. Grader and split removal omit the focused origin required by the helper, and the remaining row loses its Remove button. Moving the second workload mapping to first place also dropped focus as Move up became disabled ([WorkloadMappingEditor.svelte:198–205](../../console/src/lib/features/identity/workload-issuers/WorkloadMappingEditor.svelte#L198-L205), [WorkloadMappingEditor.svelte:258–277](../../console/src/lib/features/identity/workload-issuers/WorkloadMappingEditor.svelte#L258-L277)). A body focus fallback alone does not establish a failure if the subsequent sequence remains logical.

Pass the invoking element and a stable fallback outside the disappearing rows, such as Add grader or Add test case. On reorder, focus the moved rule’s enabled direction control. Check Tab and Shift+Tab after each operation and confirm the user can continue editing the intended group without crossing unrelated actions.

[PromptEvalPanel.svelte:235–239](../../console/src/lib/features/agents/publications/PromptEvalPanel.svelte#L235-L239) ·
[PromptEvalPanel.svelte:251–257](../../console/src/lib/features/agents/publications/PromptEvalPanel.svelte#L251-L257) ·
[PromptLabelSplitPanel.svelte:161–173](../../console/src/lib/features/agents/publications/PromptLabelSplitPanel.svelte#L161-L173) ·
[focusHandoff.ts:78–85](../../console/src/lib/a11y/focusHandoff.ts#L78-L85) ·
[focusHandoff.ts:137–164](../../console/src/lib/a11y/focusHandoff.ts#L137-L164)
