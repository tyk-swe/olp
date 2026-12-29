# Providers, plugins, routes, resources and Code mode

[Audit scope, priorities and coverage](accessibility.md)

## Level A and AA findings

### P01 · Reviewing a WASM plugin skips straight to Uninstall

**[SC 2.4.3 Focus Order (A)](https://www.w3.org/TR/WCAG22/#focus-order)**

On `/plugins`, focus **Review and approve** for a pending WASM module and press Enter. In Chromium, Firefox and WebKit with a pending module fixture, the trigger disappeared, focus fell to `body` and Tab reached **Uninstall**. The confirmation section appears before the removed trigger. Forward navigation bypasses both **Approve origins** and **Cancel**, leaving a destructive action next in sequence.

Keep the trigger and reveal the review immediately after it, or give the review heading `tabindex="-1"` and focus it on open. Verify Tab reaches approval and cancellation in order, and Cancel returns focus to **Review and approve**.

[PluginCard.svelte:121–145](../../console/src/lib/features/plugins/PluginCard.svelte#L121-L145) ·
[WasmPlugins.svelte:51–61](../../console/src/lib/features/plugins/WasmPlugins.svelte#L51-L61)

### P02 · Switching projects from an activity link restarts keyboard navigation

**[SC 3.2.2 On Input (A)](https://www.w3.org/TR/WCAG22/#on-input)**

Open `/code-mode/activity?project_id=…` with two project memberships. In Chromium with a second membership fixture, Arrow Down on **Project** changed the URL, moved focus to `body` and made **Skip to main content** the next Tab stop. The select gives no warning of this navigation. Keyboard users cannot continue browsing project choices in place.

Keep focus on the persistent select and update the scoped results and URL without a navigation reset, or provide an explicit **Apply project** button. Check both a direct activity visit and a project link. Arrow keys should stay in the select and Tab should continue to Activity view.

[CodeModeLayout.svelte:50–64](../../console/src/lib/features/code-mode/CodeModeLayout.svelte#L50-L64) ·
[CodeModeLayout.svelte:112–129](../../console/src/lib/features/code-mode/CodeModeLayout.svelte#L112-L129) ·
[CodeSectionView.svelte:12–22](../../console/src/lib/features/code-mode/CodeSectionView.svelte#L12-L22)

### P03 · Selecting the second model clears the provider wizard search and loses focus

**[SC 3.2.2 On Input (A)](https://www.w3.org/TR/WCAG22/#on-input)**

In `/providers/new` with publishing permission, select one model, filter to another and press Space on its checkbox. With a fixture of three discovered models, Chromium, Firefox and WebKit moved focus to `body`, cleared the filter and returned the next Tab to **Search models**. Crossing the two-model threshold replaces the whole list, changing keyboard context without warning.

Render one persistent list and conditionally add the bulk publication panel alongside it. Test both directions across the threshold. Keep the search string, scroll position and focus on the toggled checkbox.

[ProviderWizardRun.svelte:37–39](../../console/src/lib/features/providers/wizard/ProviderWizardRun.svelte#L37-L39) ·
[ProviderWizardRun.svelte:246–287](../../console/src/lib/features/providers/wizard/ProviderWizardRun.svelte#L246-L287) ·
[ProviderModelList.svelte:35–46](../../console/src/lib/features/providers/models/ProviderModelList.svelte#L35-L46) ·
[ProviderModelList.svelte:55–100](../../console/src/lib/features/providers/models/ProviderModelList.svelte#L55-L100)

### P04 · Code Mode activity filters extend beyond the viewport

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)**

At 320 CSS pixels on `/code-mode/activity`, Chromium measured a 451 px document. The unwrapped Activity view control expands the implicit grid column to 435 px. **Token windows**, **Apply** and **Clear** extend past the right edge even when there are no results. Reading down the page requires horizontal panning to reach these ordinary controls.

Use `grid-template-columns: minmax(0, 1fr)` on `.code-mode` and let the radio labels wrap at narrow widths. A temporary style override reduced the document width to 320 px. Check that every option and filter action fits without horizontal scrolling at that width.

[CodeModeLayout.svelte:134–138](../../console/src/lib/features/code-mode/CodeModeLayout.svelte#L134-L138) ·
[CodeDiagnostics.svelte:225–242](../../console/src/lib/features/code-mode/diagnostics/CodeDiagnostics.svelte#L225-L242) ·
[CodeDiagnostics.svelte:319–330](../../console/src/lib/features/code-mode/diagnostics/CodeDiagnostics.svelte#L319-L330) ·
[SegmentedRadioGroup.svelte:58–78](../../console/src/lib/components/SegmentedRadioGroup.svelte#L58-L78) ·
[CodeDiagnosticFilters.svelte:50–77](../../console/src/lib/features/code-mode/diagnostics/CodeDiagnosticFilters.svelte#L50-L77)

### P05 · The external secret checkbox crowds the disclosure above it

**[SC 2.5.8 Target Size (Minimum) (AA)](https://www.w3.org/TR/WCAG22/#target-size-minimum)**

On a provider with API key authentication, expand **External secret reference**. Chromium measured a 16 × 16 px checkbox and a 266 × 21 px clickable label at desktop width immediately below the summary. The author sets the input size. Even counting the full label, the 24 px spacing circle overlaps the summary. Hit testing 11.5 px above the label center reached the summary, so an imprecise tap can collapse the section.

Give the clickable label a minimum block size of 24 CSS px or add sufficient space above it. Check the expanded target and its adjacent disclosure at desktop and narrow widths.

[ProviderCredentialsSection.svelte:92–102](../../console/src/lib/features/providers/credentials/ProviderCredentialsSection.svelte#L92-L102) ·
[Advanced.svelte:25–36](../../console/src/lib/components/Advanced.svelte#L25-L36) ·
[controls.css:253–257](../../console/src/styles/controls.css#L253-L257) ·
[controls.css:426–430](../../console/src/styles/controls.css#L426-L430)

### P06 · Subscription import replaces the visible JSON field name

**[SC 2.5.3 Label in Name (A)](https://www.w3.org/TR/WCAG22/#label-in-name)**

Open the one-time import in **Create account** or **Set up a client**. Chromium exposed `Codex auth.json` for the visibly labelled `auth.json contents` with a Codex connection fixture. The same override drops “contents” for Claude and Antigravity. Speech users saying the full visible label can miss the field.

Remove the overriding `aria-label` or append the provider to the full visible label. Verify the accessible name contains the exact visible wording for all three profiles in both entry points.

[AccountEnrollment.svelte:41–58](../../console/src/lib/features/code-mode/accounts/AccountEnrollment.svelte#L41-L58) ·
[AccountEnrollment.svelte:217–228](../../console/src/lib/features/code-mode/accounts/AccountEnrollment.svelte#L217-L228) ·
[JsonField.svelte:81–94](../../console/src/lib/components/JsonField.svelte#L81-L94) ·
[AccountEditor.svelte:140–150](../../console/src/lib/features/code-mode/accounts/AccountEditor.svelte#L140-L150) ·
[SetupWizardAccountStep.svelte:164–172](../../console/src/lib/features/code-mode/setup/SetupWizardAccountStep.svelte#L164-L172)

### P07 · Account creation can reject Save without any error

**[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)**

On `/code-mode/accounts`, choose **Create account** and **New connection**. Fill Account name and add a valid native model, then press **Save** without creating the connection. With a subscription service fixture, focus stayed on Save and the dialog contained no error. Validation reports missing provider and credential, but the creation branch omits the provider error and the credential block requires a provider ID. Users get no explanation of how to continue.

Display the connection error beside **Subscription service** and tie it to the picker. If installation is needed, show that prerequisite in the error summary. Retest with and without installed services. A failed Save should announce the missing step and lead to an available remedy.

[drafts.ts:91–104](../../console/src/lib/features/code-mode/drafts.ts#L91-L104) ·
[AccountEditor.svelte:104–118](../../console/src/lib/features/code-mode/accounts/AccountEditor.svelte#L104-L118) ·
[AccountEditor.svelte:136–138](../../console/src/lib/features/code-mode/accounts/AccountEditor.svelte#L136-L138) ·
[SubscriptionProviderPicker.svelte:146–152](../../console/src/lib/features/code-mode/accounts/SubscriptionProviderPicker.svelte#L146-L152) ·
[SubscriptionProviderPicker.svelte:188–217](../../console/src/lib/features/code-mode/accounts/SubscriptionProviderPicker.svelte#L188-L217) ·
[ResourceEditorForm.svelte:81–90](../../console/src/lib/features/code-mode/ResourceEditorForm.svelte#L81-L90) ·
[ResourceEditorForm.svelte:126–137](../../console/src/lib/features/code-mode/ResourceEditorForm.svelte#L126-L137)

### P09 · Disclosed model IDs force both catalogs to scroll sideways

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)**

At 320 CSS pixels, open `/models/catalog` or `/catalog/public/[projectId]` with upstream model disclosure enabled. With a fixture containing `gemini-` followed by 88 letters, Chromium measured a 737 px document in both views. The card wraps headings and definition values but leaves the disclosed models paragraph unbreakable. Zoom users must pan to read the ID.

Allow `overflow-wrap: anywhere` on `.catalog-card` or the disclosure paragraph. An in-browser override returned the public catalog to 320 px. Verify both views with several long IDs, including one without hyphens, and preserve the text when copied.

[CatalogPage.svelte:97–100](../../console/src/lib/features/providers/model-catalog/CatalogPage.svelte#L97-L100) ·
[CatalogPage.svelte:145–149](../../console/src/lib/features/providers/model-catalog/CatalogPage.svelte#L145-L149) ·
[CatalogPage.svelte:162–184](../../console/src/lib/features/providers/model-catalog/CatalogPage.svelte#L162-L184)

### P10 · Adjacent Code Mode checkboxes can toggle the wrong account, key or service

**[SC 2.5.8 Target Size (Minimum) (AA)](https://www.w3.org/TR/WCAG22/#target-size-minimum)**

In **Create pool**, choose shared access with multiple accounts and keys. In the manual route editor, enable research for an eligible Z.ai account. With short fixture names in Chromium, consecutive clickable labels were 21 CSS px high with centers 21 px apart in all three groups. The author sizes the checkboxes to 16 px. Even including each label, adjacent 24 px diameter spacing circles intersect. Imprecise taps can change access or enable the wrong service.

Give each full label at least 24 CSS px of height or space the rows so circles clear neighboring targets. Retest single-line names at desktop and narrow widths, including the unavailable rows.

[PoolEditor.svelte:149–179](../../console/src/lib/features/code-mode/PoolEditor.svelte#L149-L179) ·
[PoolEditor.svelte:222–252](../../console/src/lib/features/code-mode/PoolEditor.svelte#L222-L252) ·
[PoolEditor.svelte:263–267](../../console/src/lib/features/code-mode/PoolEditor.svelte#L263-L267) ·
[CodeResearchFields.svelte:56–64](../../console/src/lib/features/code-mode/routes/CodeResearchFields.svelte#L56-L64) ·
[controls.css:253–257](../../console/src/styles/controls.css#L253-L257) ·
[controls.css:426–430](../../console/src/styles/controls.css#L426-L430)

### P11 · Setup progress loses the current step or total step count

**[SC 1.3.1 Info and Relationships (A)](https://www.w3.org/TR/WCAG22/#info-and-relationships)**

Advance from Client to Access in `/code-mode` with an existing account fixture. Both steps produce the same three plain list items in the accessibility tree. Only CSS marks the current and completed items. In `/providers/new` at 320 px, the current item has `aria-current`, but the only visible step count is `aria-hidden` and the other item is removed with `display: none`. A screen reader user loses the progress information available visually.

Set `aria-current="step"` for the active Code Mode item and add completed text for previous steps. Expose the provider count at narrow widths. Verify the current name, position and total on advance and Back in both wizards.

[CodeSetupWizard.svelte:261–269](../../console/src/lib/features/code-mode/setup/CodeSetupWizard.svelte#L261-L269) ·
[CodeSetupWizard.svelte:400–410](../../console/src/lib/features/code-mode/setup/CodeSetupWizard.svelte#L400-L410) ·
[ProviderWizardRun.svelte:155–173](../../console/src/lib/features/providers/wizard/ProviderWizardRun.svelte#L155-L173) ·
[ProviderWizardRun.svelte:441–454](../../console/src/lib/features/providers/wizard/ProviderWizardRun.svelte#L441-L454)

### P12 · Plugin permission errors leave the offending origin unidentified

**[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)**

In **Plugins → Permissions**, enter `https://example.test` as Custom origin 1 and `https://example.org/foo` as Custom origin 2. With a managed build fixture, **Save permissions** focused a general HTTPS formatting error. Both fields remained unmarked. Validation combines suggestions and custom inputs and discards the failing index. Normalized duplicates are also reported without identifying either item. The same editor handles installation approval.

Keep each origin’s source and index through validation. Show the reason at the affected input and name it in the summary. Test a path in row 2 and a duplicate of a suggested origin. Focus must reach a correction and identify both conflicting entries.

[permissions.ts:12–35](../../console/src/lib/features/plugins/builds/permissions.ts#L12-L35) ·
[NetworkAccess.svelte:70–75](../../console/src/lib/features/plugins/builds/NetworkAccess.svelte#L70-L75) ·
[NetworkAccess.svelte:133–148](../../console/src/lib/features/plugins/builds/NetworkAccess.svelte#L133-L148) ·
[NetworkAccess.svelte:161–166](../../console/src/lib/features/plugins/builds/NetworkAccess.svelte#L161-L166) ·
[PluginPermissionsDrawer.svelte:15–27](../../console/src/lib/features/plugins/builds/PluginPermissionsDrawer.svelte#L15-L27) ·
[StageAndApproveDrawer.svelte:194–203](../../console/src/lib/features/plugins/builds/StageAndApproveDrawer.svelte#L194-L203)

### P13 · Code Mode marks valid alias and recovery fields invalid

**[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)**

In **Create route manually**, add `alpha` as an exposed model. Enable aliases and map `first` and `-second` to `alpha`. Press **Save draft**. Chromium marked both names and both valid target selectors invalid. Only the second alias violates the name pattern. Recovery pool errors also mark every row, and the direct versus fallback conflict marks the participation checkbox without identifying the conflicting model. These errors can lead users to change working assignments.

Return errors indexed by row ID, model and field. Include the affected label in the text, link descriptions only to relevant controls and focus the first affected field. Verify a bad second row leaves the first row valid, including when rows are removed or reordered.

[routeDraft.ts:97–150](../../console/src/lib/features/code-mode/routes/routeDraft.ts#L97-L150) ·
[routeDraft.ts:201–214](../../console/src/lib/features/code-mode/routes/routeDraft.ts#L201-L214) ·
[CodeRewritingFields.svelte:188–219](../../console/src/lib/features/code-mode/routes/CodeRewritingFields.svelte#L188-L219) ·
[CodeRewritingFields.svelte:235–256](../../console/src/lib/features/code-mode/routes/CodeRewritingFields.svelte#L235-L256) ·
[CodeRewritingFields.svelte:269–285](../../console/src/lib/features/code-mode/routes/CodeRewritingFields.svelte#L269-L285) ·
[CodePaidRoutingFields.svelte:36–45](../../console/src/lib/features/code-mode/routes/CodePaidRoutingFields.svelte#L36-L45) ·
[CodePaidRoutingFields.svelte:56–73](../../console/src/lib/features/code-mode/routes/CodePaidRoutingFields.svelte#L56-L73)

### P14 · Route validation omits which repeated setting failed

**[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)**

In `/routes/new` with a valid model and slug, add two fallback routes and give only the second an invalid slug such as `!`. **Save & publish** focused the message “Every fallback names another route by its slug.” Neither row was identified. The validator also drops the offending index for an invalid shadow rate among several targets and combines daily and monthly cap errors. Users must inspect each similar field individually.

Return the row and field with the validation result. Identify the faulty control in the summary, expand its options and link an inline error. Check fallback 2, shadow rate 2 and a bad monthly cap with otherwise valid inputs.

[routeEditor.ts:57–64](../../console/src/lib/features/routes/drafts/routeEditor.ts#L57-L64) ·
[routeEditor.ts:116–125](../../console/src/lib/features/routes/drafts/routeEditor.ts#L116-L125) ·
[routeEditor.ts:178–186](../../console/src/lib/features/routes/drafts/routeEditor.ts#L178-L186) ·
[routeDraftInput.ts:71–77](../../console/src/lib/features/routes/drafts/routeDraftInput.ts#L71-L77) ·
[routeDraftInput.ts:89–92](../../console/src/lib/features/routes/drafts/routeDraftInput.ts#L89-L92) ·
[RouteTargets.svelte:175–190](../../console/src/lib/features/routes/drafts/RouteTargets.svelte#L175-L190) ·
[RouteResilienceEditor.svelte:208–240](../../console/src/lib/features/routes/drafts/RouteResilienceEditor.svelte#L208-L240) ·
[RouteResilienceEditor.svelte:325–340](../../console/src/lib/features/routes/drafts/RouteResilienceEditor.svelte#L325-L340)

### P15 · Retry guidance omits the rule that blocked publication

**[SC 3.3.3 Error Suggestion (AA)](https://www.w3.org/TR/WCAG22/#error-suggestion)**

On a valid route, enable **Connection failures**, keep Base backoff at 200 ms and set Maximum backoff to 1 ms. Chromium showed only the retry count range and 60,000 ms ceiling. Both values meet those instructions, yet the maximum must also be at least the base. A similar omission affects Code Mode account concurrency above 2,147,483,647, where the form disables native validation and the custom error mentions only the lower bound. Users can follow the advice and still fail.

Give a reason for the actual failed condition, using the displayed rule and field names. For this example, suggest a maximum of at least 200 ms or a smaller base. Include both concurrency bounds. Test that following the message clears each error.

[routeEditor.ts:140–152](../../console/src/lib/features/routes/drafts/routeEditor.ts#L140-L152) ·
[RouteResilienceEditor.svelte:138–147](../../console/src/lib/features/routes/drafts/RouteResilienceEditor.svelte#L138-L147) ·
[RouteResilienceEditor.svelte:257–305](../../console/src/lib/features/routes/drafts/RouteResilienceEditor.svelte#L257-L305) ·
[drafts.ts:98–102](../../console/src/lib/features/code-mode/drafts.ts#L98-L102) ·
[AccountEditor.svelte:175–187](../../console/src/lib/features/code-mode/accounts/AccountEditor.svelte#L175-L187) ·
[ResourceEditorForm.svelte:126–128](../../console/src/lib/features/code-mode/ResourceEditorForm.svelte#L126-L128)

### P16 · Model IDs and publication slugs lack actionable format corrections

**[SC 3.3.3 Error Suggestion (AA)](https://www.w3.org/TR/WCAG22/#error-suggestion)**

Enter `-bad` in the provider wizard’s single Model slug, a bulk slug or a Code Mode model input. The wizard and model input reproduced generic invalid-value messages in Chromium. The bulk preview uses the same generic route guidance. The validators know the allowed first character, character set and length, but users have to infer those rules.

Share a validation message specific to each grammar. For `-bad`, explain that the ID must start with an ASCII letter or digit and offer `model-1`. Verify invalid first characters, unsupported punctuation, overlength values and malformed wildcard routes yield useful corrections in each entry point.

[routeIdentity.ts:1–17](../../console/src/lib/routeIdentity.ts#L1-L17) ·
[ProviderWizardRun.svelte:288–295](../../console/src/lib/features/providers/wizard/ProviderWizardRun.svelte#L288-L295) ·
[bulkPublish.ts:71–82](../../console/src/lib/features/routes/bulkPublish.ts#L71-L82) ·
[BulkRoutePublishPanel.svelte:83–96](../../console/src/lib/features/routes/BulkRoutePublishPanel.svelte#L83-L96) ·
[BulkPublishModelsDrawer.svelte:77–79](../../console/src/lib/features/providers/provider-models/BulkPublishModelsDrawer.svelte#L77-L79) ·
[BulkPublishModelsDrawer.svelte:159–171](../../console/src/lib/features/providers/provider-models/BulkPublishModelsDrawer.svelte#L159-L171) ·
[drafts.ts:27–38](../../console/src/lib/features/code-mode/drafts.ts#L27-L38) ·
[ModelTagInput.svelte:37–48](../../console/src/lib/features/code-mode/ModelTagInput.svelte#L37-L48) ·
[AccountEditor.svelte:163–171](../../console/src/lib/features/code-mode/accounts/AccountEditor.svelte#L163-L171) ·
[RouteEditor.svelte:111–119](../../console/src/lib/features/code-mode/routes/RouteEditor.svelte#L111-L119) ·
[SetupWizardAccountStep.svelte:173–182](../../console/src/lib/features/code-mode/setup/SetupWizardAccountStep.svelte#L173-L182)

### P17 · Selection totals change outside status regions

**[SC 4.1.3 Status Messages (AA)](https://www.w3.org/TR/WCAG22/#status-messages)**

Use **Select all** in provider discovery, the page checkbox on `/models` or the provider Models tab, or **Select all** during runner activation. The new totals are plain text or a fieldset legend. The existing filter status counts matches. **Edit capabilities** also updates a count in its legend. A user hearing the current checkbox state alone cannot tell how many items are now included across filters or how close they are to a limit.

Keep a polite atomic status mounted near each selection group, including before the inventory bulk bar appears. Announce the resulting total and applicable limit once per action. Verify zero, one, many and a filtered selection that retains hidden items without reading the whole list.

[ProviderModelList.svelte:55–83](../../console/src/lib/features/providers/models/ProviderModelList.svelte#L55-L83) ·
[ModelInventoryWorkspace.svelte:343–363](../../console/src/lib/features/providers/provider-models/ModelInventoryWorkspace.svelte#L343-L363) ·
[ProviderModelsSection.svelte:52–54](../../console/src/lib/features/providers/models/ProviderModelsSection.svelte#L52-L54) ·
[CapabilityEditor.svelte:109–122](../../console/src/lib/features/providers/provider-models/CapabilityEditor.svelte#L109-L122) ·
[ActivationForm.svelte:110–150](../../console/src/lib/features/code-mode/runners/ActivationForm.svelte#L110-L150)

### P18 · Code Mode can announce a compatibility check without its result

**[SC 4.1.3 Status Messages (AA)](https://www.w3.org/TR/WCAG22/#status-messages)**

Choose **Codex CLI** in **Set up a client**, then Continue with an existing account. During a delayed incompatible response fixture, focus remained on **Just me**. “Checking client compatibility…” had `role="status"`, but the explanation for the disabled **Create and publish** button arrived as a `note`. A partial compatibility result is an ordinary paragraph. Screen reader users can miss the outcome and the instruction to change settings.

Update an existing polite status with the outcome and next action, including partial support and translation requirements. Verify each response gives a single complete message without moving focus.

[SetupWizardRouteStep.svelte:81–105](../../console/src/lib/features/code-mode/setup/SetupWizardRouteStep.svelte#L81-L105) ·
[SetupWizardRouteStep.svelte:218–238](../../console/src/lib/features/code-mode/setup/SetupWizardRouteStep.svelte#L218-L238) ·
[SetupWizardRouteStep.svelte:262–271](../../console/src/lib/features/code-mode/setup/SetupWizardRouteStep.svelte#L262-L271) ·
[Callout.svelte:18–32](../../console/src/lib/components/Callout.svelte#L18-L32)

### P19 · Successful agent deletion and runner upgrade lack completion announcements

**[SC 4.1.3 Status Messages (AA)](https://www.w3.org/TR/WCAG22/#status-messages)**

With a simulated empty success response to **Delete agent** on `/provider-resources`, Chromium exposed “Resource deleted.” only in a `region` after the waiting status disappeared. On `/code-mode/accounts`, a simulated upgrade requiring republication replaced the form with a `note` while focus fell to `body`. Users can miss deletion confirmation or the instruction to republish before inference resumes.

Announce deletion and upgrade completion in a persistent status. If the form disappears, focus a summary instead. Include the republication requirement for affected routes. Test both success responses without announcing raw JSON, credentials or an entire route list.

[AgentResources.svelte:59–63](../../console/src/lib/features/resources/AgentResources.svelte#L59-L63) ·
[AgentResources.svelte:179–183](../../console/src/lib/features/resources/AgentResources.svelte#L179-L183) ·
[CodeBlock.svelte:21–28](../../console/src/lib/components/CodeBlock.svelte#L21-L28) ·
[UpgradeRunnerDialog.svelte:26–43](../../console/src/lib/features/code-mode/runners/UpgradeRunnerDialog.svelte#L26-L43) ·
[UpgradeRunnerDialog.svelte:59–68](../../console/src/lib/features/code-mode/runners/UpgradeRunnerDialog.svelte#L59-L68) ·
[Callout.svelte:18–32](../../console/src/lib/components/Callout.svelte#L18-L32)

### P20 · Client setup and pool creation expand around long identifiers

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)**

At 320 CSS px, choose an existing subscription in **Set up a client**. A fixture with a 100-character model ID made the 304 px drawer content scroll to 725 px, pushing even the client choices sideways. In **Create pool**, a 73-character account name expanded the same area to 498 px. Both lengths are permitted and the ordinary text can wrap.

Allow breaks anywhere in the available-model text and pool names and constrain the grid and flex children to their container. A temporary wrapping rule removed both overflows. Retest with long names and IDs and verify the entire form, including its actions, fits at 320 px.

[SetupWizardAccountStep.svelte:108–134](../../console/src/lib/features/code-mode/setup/SetupWizardAccountStep.svelte#L108-L134) ·
[PoolEditor.svelte:151–168](../../console/src/lib/features/code-mode/PoolEditor.svelte#L151-L168) ·
[PoolEditor.svelte:225–240](../../console/src/lib/features/code-mode/PoolEditor.svelte#L225-L240) ·
[PoolEditor.svelte:263–271](../../console/src/lib/features/code-mode/PoolEditor.svelte#L263-L271) ·
[AccountEditor.svelte:154–169](../../console/src/lib/features/code-mode/accounts/AccountEditor.svelte#L154-L169) ·
[drafts.ts:27–38](../../console/src/lib/features/code-mode/drafts.ts#L27-L38)

### P21 · Individual model and account cells require horizontal panning

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)**

At 320 CSS px with the long-name fixtures, the Model cell on `/models` was 724 px wide. In `/code-mode/pools`, expanding the account count produced a 508 px Accounts cell. Reading one name requires panning within the table. The [W3C reflow guidance](https://www.w3.org/WAI/WCAG22/Understanding/reflow.html) distinguishes the table’s two-dimensional layout from text in an individual cell.

Allow `overflow-wrap: anywhere` for the model display name and expanded account and key names. A temporary override brought the individual cells below 320 px. Check both the global and provider-scoped tables and ensure each name fits in the visible cell area while table scrolling remains available.

[ModelInventoryTable.svelte:100–105](../../console/src/lib/features/providers/provider-models/ModelInventoryTable.svelte#L100-L105) ·
[ModelInventoryTable.svelte:215–217](../../console/src/lib/features/providers/provider-models/ModelInventoryTable.svelte#L215-L217) ·
[ProviderModelsSection.svelte:52–54](../../console/src/lib/features/providers/models/ProviderModelsSection.svelte#L52-L54) ·
[CodePoolList.svelte:62–88](../../console/src/lib/features/code-mode/CodePoolList.svelte#L62-L88) ·
[tables.css:19–24](../../console/src/styles/tables.css#L19-L24) ·
[tables.css:52–55](../../console/src/styles/tables.css#L52-L55)

### P22 · Runner forms mark only some mandatory inputs

**[SC 3.3.2 Labels or Instructions (A)](https://www.w3.org/TR/WCAG22/#labels-or-instructions)**

Under `/code-mode/accounts`, open **Add plugin account** with multiple approved builds, then inspect **Activate account** on a signed-in runner. The required-field legend marks Account name and Billing but leaves the mandatory build, provider and protocol unmarked. The Models legend gives only a maximum. Chromium’s runner fixture exposed Billing as required and Protocol without the required state. Users who rely on the markers discover missing prerequisites only on submission.

Set `required` on both build and provider input variants and on Protocol. Tell users to choose 1–100 models in the group legend. Verify the visual markers and accessible required states agree with the validator before submission.

[LaunchForm.svelte:97–130](../../console/src/lib/features/code-mode/runners/LaunchForm.svelte#L97-L130) ·
[ActivationForm.svelte:85–101](../../console/src/lib/features/code-mode/runners/ActivationForm.svelte#L85-L101) ·
[ActivationForm.svelte:130–156](../../console/src/lib/features/code-mode/runners/ActivationForm.svelte#L130-L156) ·
[drafts.ts:85–97](../../console/src/lib/features/code-mode/runners/drafts.ts#L85-L97) ·
[drafts.ts:145–164](../../console/src/lib/features/code-mode/runners/drafts.ts#L145-L164) ·
[FormRequiredLegend.svelte:5–7](../../console/src/lib/components/FormRequiredLegend.svelte#L5-L7)

### P23 · Native resource uploads give contradictory size instructions

**[SC 3.3.2 Labels or Instructions (A)](https://www.w3.org/TR/WCAG22/#labels-or-instructions)**

Select **Skill** creation in `/provider-resources`. The file picker says “4 MiB total.” Using a fixture route, Chromium sent a 5 MiB file to the intercepted request, while a 64 MiB file triggered “Uploads are limited to 64 MiB in this console.” The calculation includes metadata and per-file overhead. The shared container upload picker carries the same hint. Users cannot tell which size to prepare.

Generate the hint and correction from the same effective limit. Explain that the total includes metadata and show any lower endpoint limit separately. Verify one-file and multi-file cases below and above the actual threshold. These measurements cover console validation only.

[NativeResourceFields.svelte:144–161](../../console/src/lib/features/resources/NativeResourceFields.svelte#L144-L161) ·
[nativeLifecycle.ts:54](../../console/src/lib/features/resources/nativeLifecycle.ts#L54) ·
[nativeLifecycle.ts:184–197](../../console/src/lib/features/resources/nativeLifecycle.ts#L184-L197) ·
[nativeLifecycle.test.ts:97–109](../../console/src/lib/features/resources/nativeLifecycle.test.ts#L97-L109)

### P24 · Billing import leaves mandatory fields indistinguishable from optional ones

**[SC 3.3.2 Labels or Instructions (A)](https://www.w3.org/TR/WCAG22/#labels-or-instructions)**

In a supported provider’s **Billing import** form, compare Azure’s mandatory Container with the optional Storage directory prefix. Both have plain labels with no required state or general instruction. The source also requires Bedrock report fields, Vertex billing and export IDs, and credentials that vary with authentication mode and whether an import already exists. Users have to submit to learn which values can be omitted.

Derive visible and programmatic requirements from the same conditions as the validator. Add the required marker legend and explain when an existing credential can be retained. Check create and edit modes for each billing source, including credential replacement.

[ProviderDetail.svelte:138–153](../../console/src/lib/features/providers/ProviderDetail.svelte#L138-L153) ·
[BillingImportFields.svelte:52–97](../../console/src/lib/features/providers/billing/BillingImportFields.svelte#L52-L97) ·
[BillingImportFields.svelte:101–131](../../console/src/lib/features/providers/billing/BillingImportFields.svelte#L101-L131) ·
[BillingImportFields.svelte:133–175](../../console/src/lib/features/providers/billing/BillingImportFields.svelte#L133-L175) ·
[billingImportForm.ts:148–206](../../console/src/lib/features/providers/billing/billingImportForm.ts#L148-L206)

## Other observed risks

### P08 · Provider setup discards health policy errors returned by the API

**[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)**

In `/providers/new`, edit **Advanced settings → Health and failover** and submit. A simulated HTTP 400 containing only a field error on `configuration.options.health_policy.failure_threshold` for a locally valid value left no error text or invalid control in Chromium. The shared action suppresses the summary for mapped fields, but the wizard passes only the profile error to the nested editor. This is conditional on a server-only rejection. The current [client checks](../../console/src/lib/features/settings/validation.ts#L41-L114) and [server limits](../../internal/routing/health.go#L189-L231) normally agree. The [local editor](../../console/src/lib/features/providers/configuration/ProviderHealthPolicyEditor.svelte#L76-L84) can display its own checks and [mapped field errors](../../console/src/lib/features/providers/configuration/ProviderHealthPolicyEditor.svelte#L116-L140). The injected rejection isolates the error path. No ordinary out-of-range value was shown to bypass those checks.

Forward the full error map, open both enclosing disclosures on health errors and retain a summary for any error without a rendered control. Stub each mapped field in turn and verify the corresponding input receives its message and focus.

[connectionValidation.ts:106–130](../../console/src/lib/features/providers/wizard/connectionValidation.ts#L106-L130) ·
[operation.svelte.ts:28–47](../../console/src/lib/features/providers/wizard/operation.svelte.ts#L28-L47) ·
[action.svelte.ts:26–29](../../console/src/lib/editing/action.svelte.ts#L26-L29) ·
[ProviderConnectorForm.svelte:117–128](../../console/src/lib/features/providers/configuration/ProviderConnectorForm.svelte#L117-L128) ·
[ProviderConnectorForm.svelte:160–168](../../console/src/lib/features/providers/configuration/ProviderConnectorForm.svelte#L160-L168) ·
[ProviderProfileEditor.svelte:62–72](../../console/src/lib/features/providers/configuration/ProviderProfileEditor.svelte#L62-L72) ·
[ProviderProfileEditor.svelte:179–181](../../console/src/lib/features/providers/configuration/ProviderProfileEditor.svelte#L179-L181)
