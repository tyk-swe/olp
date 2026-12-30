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

Open `/code-mode/activity?project_id=…` with multiple project memberships. In Chromium, Arrow Down on **Project** changed the URL, moved focus to `body` and made **Skip to main content** the next Tab stop. The select gives no warning of this navigation. Keyboard users cannot continue browsing project choices in place. On a direct visit without the query parameter the same change kept focus on Project.

Keep focus on the persistent select and update the scoped results and URL without a navigation reset, or provide an explicit **Apply project** button. Check both a direct activity visit and a project link. Arrow keys should stay in the select and Tab should continue to Activity view.

[CodeModeLayout.svelte:50–64](../../console/src/lib/features/code-mode/CodeModeLayout.svelte#L50-L64) ·
[CodeModeLayout.svelte:112–129](../../console/src/lib/features/code-mode/CodeModeLayout.svelte#L112-L129) ·
[CodeSectionView.svelte:12–22](../../console/src/lib/features/code-mode/CodeSectionView.svelte#L12-L22)

### P03 · Selecting the second model clears the provider wizard search and loses focus

**[SC 3.2.2 On Input (A)](https://www.w3.org/TR/WCAG22/#on-input)**

In `/providers/new` with publishing permission, clear the initial selection, select one model, filter to another and press Space on its checkbox. With a fixture of three discovered models, Chromium, Firefox and WebKit moved focus to `body`, cleared the filter and returned the next Tab to **Search models**. Crossing the two-model threshold replaces the whole list, changing keyboard context without warning.

Render one persistent list and conditionally add the bulk publication panel alongside it. Test both directions across the threshold. Keep the search string, scroll position and focus on the toggled checkbox.

[ProviderWizardRun.svelte:37–39](../../console/src/lib/features/providers/wizard/ProviderWizardRun.svelte#L37-L39) ·
[ProviderWizardRun.svelte:246–287](../../console/src/lib/features/providers/wizard/ProviderWizardRun.svelte#L246-L287) ·
[ProviderModelList.svelte:35–46](../../console/src/lib/features/providers/models/ProviderModelList.svelte#L35-L46) ·
[ProviderModelList.svelte:55–100](../../console/src/lib/features/providers/models/ProviderModelList.svelte#L55-L100)

### P05 · Secret and translation checkboxes crowd the disclosure above them

**[SC 2.5.8 Target Size (Minimum) (AA)](https://www.w3.org/TR/WCAG22/#target-size-minimum)**

On a provider with API key authentication, expand **External secret reference**. Chromium measured a 16 × 16 px checkbox and a 266 × 21 px clickable label at desktop width immediately below the summary. The author sets the input size and uses a standalone flex label. Even counting the full label, the 24 px spacing circle overlaps the summary. Hit testing 11.5 px above the label center reached the summary, so an imprecise tap can collapse the section.

In **Code Mode → Create route manually**, expand **Protocol translation & compatibility**. At 320 × 256 the clickable label for **Translate between client protocols** measured 268 × 21 CSS px in Chromium and 283 × 21 in Firefox and WebKit. The summary ends exactly where the label starts. A point 11.5 px above the label center hit the summary in all three browsers.

Give the clickable label a minimum block size of 24 CSS px or add sufficient space above it. Check the expanded target and its adjacent disclosure at desktop and narrow widths.

[ProviderCredentialsSection.svelte:92–102](../../console/src/lib/features/providers/credentials/ProviderCredentialsSection.svelte#L92-L102) ·
[RouteEditor.svelte:123–134](../../console/src/lib/features/code-mode/routes/RouteEditor.svelte#L123-L134) ·
[CodePublicationOptIns.svelte:12–21](../../console/src/lib/features/code-mode/routes/CodePublicationOptIns.svelte#L12-L21) ·
[Advanced.svelte:25–36](../../console/src/lib/components/Advanced.svelte#L25-L36) ·
[CheckField.svelte:11–14](../../console/src/lib/components/CheckField.svelte#L11-L14) ·
[controls.css:297–301](../../console/src/styles/controls.css#L297-L301) ·
[controls.css:470–474](../../console/src/styles/controls.css#L470-L474)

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

On `/code-mode/accounts`, choose **Create account** and **New connection**. With no existing project connections the creation form opens directly. Fill Account name and add a valid native model, then press **Save** without creating the connection. With a subscription service fixture, Chromium kept focus on Save and the dialog contained no error. Validation reports missing provider and credential, but the creation branch omits the provider error and the credential block requires a provider ID. Users get no explanation of how to continue.

Display the connection error beside **Subscription service** and tie it to the picker. If installation is needed, show that prerequisite in the error summary. Retest with and without installed services. A failed Save should announce the missing step and lead to an available remedy.

[drafts.ts:91–104](../../console/src/lib/features/code-mode/drafts.ts#L91-L104) ·
[AccountEditor.svelte:104–118](../../console/src/lib/features/code-mode/accounts/AccountEditor.svelte#L104-L118) ·
[AccountEditor.svelte:136–138](../../console/src/lib/features/code-mode/accounts/AccountEditor.svelte#L136-L138) ·
[SubscriptionProviderPicker.svelte:63–74](../../console/src/lib/features/code-mode/accounts/SubscriptionProviderPicker.svelte#L63-L74) ·
[SubscriptionProviderPicker.svelte:146–152](../../console/src/lib/features/code-mode/accounts/SubscriptionProviderPicker.svelte#L146-L152) ·
[SubscriptionProviderPicker.svelte:188–217](../../console/src/lib/features/code-mode/accounts/SubscriptionProviderPicker.svelte#L188-L217) ·
[ResourceEditorForm.svelte:81–90](../../console/src/lib/features/code-mode/ResourceEditorForm.svelte#L81-L90) ·
[ResourceEditorForm.svelte:126–137](../../console/src/lib/features/code-mode/ResourceEditorForm.svelte#L126-L137)

### P09 · Disclosed model IDs force both catalogs to scroll sideways

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)**

At 320 CSS pixels, open `/models/catalog` or `/catalog/public/[projectId]` with upstream model disclosure enabled. With a fixture containing `gemini-` followed by 88 letters, Chromium measured a 737 px document in both views. The card wraps headings and definition values but leaves the disclosed models paragraph unbreakable. Zoom users must pan to read the ID.

Allow `overflow-wrap: anywhere` on `.catalog-card` or the disclosure paragraph. An in-browser override returned both catalogs to 320 px. Verify both views with several long IDs, including one without hyphens, and preserve the text when copied.

[CatalogPage.svelte:97–100](../../console/src/lib/features/providers/model-catalog/CatalogPage.svelte#L97-L100) ·
[CatalogPage.svelte:145–149](../../console/src/lib/features/providers/model-catalog/CatalogPage.svelte#L145-L149) ·
[CatalogPage.svelte:162–184](../../console/src/lib/features/providers/model-catalog/CatalogPage.svelte#L162-L184)

### P10 · Adjacent Code Mode checkboxes can toggle the wrong account, key or service

**[SC 2.5.8 Target Size (Minimum) (AA)](https://www.w3.org/TR/WCAG22/#target-size-minimum)**

In **Create pool**, choose shared access with multiple accounts and keys. In the manual route editor, enable research for an eligible Z.ai account. With short fixture names in Chromium, consecutive clickable labels were 21 CSS px high with centers 21 px apart in all three groups. These are standalone rows with author-sized 16 px checkboxes. Even including each label, adjacent 24 px diameter spacing circles intersect. Imprecise taps can change access or enable the wrong service.

Give each full label at least 24 CSS px of height or space the rows so circles clear neighboring targets. Retest single-line names at desktop and narrow widths, including the unavailable rows.

[PoolEditor.svelte:149–179](../../console/src/lib/features/code-mode/PoolEditor.svelte#L149-L179) ·
[PoolEditor.svelte:222–252](../../console/src/lib/features/code-mode/PoolEditor.svelte#L222-L252) ·
[PoolEditor.svelte:263–267](../../console/src/lib/features/code-mode/PoolEditor.svelte#L263-L267) ·
[CodeResearchFields.svelte:56–64](../../console/src/lib/features/code-mode/routes/CodeResearchFields.svelte#L56-L64) ·
[controls.css:297–301](../../console/src/styles/controls.css#L297-L301) ·
[controls.css:470–474](../../console/src/styles/controls.css#L470-L474)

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

Use **Select all** in provider discovery, the page checkbox on `/models` or the provider Models tab, or **Select all** during runner activation. After selecting a second discovered model in Chromium, the visible total changed to “2 selected” while the status regions were empty. The new totals are plain text or a fieldset legend. The existing filter status counts matches. **Edit capabilities** also updates a count in its legend. A user hearing the current checkbox state alone cannot tell how many items are now included across filters or how close they are to a limit.

Keep a polite atomic status mounted near each selection group, including before the inventory bulk bar appears. Announce the resulting total and applicable limit once per action. Verify zero, one, many and a filtered selection that retains hidden items without reading the whole list.

[ProviderModelList.svelte:55–83](../../console/src/lib/features/providers/models/ProviderModelList.svelte#L55-L83) ·
[ModelInventoryWorkspace.svelte:343–363](../../console/src/lib/features/providers/provider-models/ModelInventoryWorkspace.svelte#L343-L363) ·
[BulkActionBar.svelte:12–19](../../console/src/lib/components/BulkActionBar.svelte#L12-L19) ·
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

On `/provider-resources`, open **More provider resource actions → List and manage agents → Create or manage an agent by ID**. Enter a fixture key and valid agent ID, then confirm **Delete agent** against an intercepted HTTP 204. Chromium exposed “Resource deleted.” only in a `region` after the waiting status disappeared. On `/code-mode/accounts`, a simulated upgrade requiring republication replaced the form with a `note` while focus fell to `body`. Users can miss deletion confirmation or the instruction to republish before inference resumes.

Announce deletion and upgrade completion in a persistent status. If the form disappears, focus a summary instead. Include the republication requirement for affected routes. Test both success responses without announcing raw JSON, credentials or an entire route list.

[ProviderResourcesPage.svelte:118–123](../../console/src/lib/features/resources/ProviderResourcesPage.svelte#L118-L123) ·
[ProviderResourcesPage.svelte:240–255](../../console/src/lib/features/resources/ProviderResourcesPage.svelte#L240-L255) ·
[AgentResources.svelte:73–79](../../console/src/lib/features/resources/AgentResources.svelte#L73-L79) ·
[AgentResources.svelte:190–204](../../console/src/lib/features/resources/AgentResources.svelte#L190-L204) ·
[CodeBlock.svelte:21–28](../../console/src/lib/components/CodeBlock.svelte#L21-L28) ·
[UpgradeRunnerDialog.svelte:26–43](../../console/src/lib/features/code-mode/runners/UpgradeRunnerDialog.svelte#L26-L43) ·
[UpgradeRunnerDialog.svelte:59–68](../../console/src/lib/features/code-mode/runners/UpgradeRunnerDialog.svelte#L59-L68) ·
[Callout.svelte:18–32](../../console/src/lib/components/Callout.svelte#L18-L32)

### P20 · Client setup and pool creation expand around long identifiers

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)**

At 320 CSS px, choose an existing subscription in **Set up a client**. In Chromium a fixture with a model ID of 100 lowercase `m` characters made the 304 px drawer content scroll to 1,218 px, pushing even the client choices sideways. In **Create pool**, an account name of 73 lowercase `n` characters expanded the same area to 602 px. Both lengths are permitted and the ordinary text can wrap.

Allow breaks anywhere in the available-model text and pool names and constrain the grid and flex children to their container. A temporary wrapping rule removed both overflows. Retest with long names and IDs and verify the entire form, including its actions, fits at 320 px.

[SetupWizardAccountStep.svelte:108–134](../../console/src/lib/features/code-mode/setup/SetupWizardAccountStep.svelte#L108-L134) ·
[PoolEditor.svelte:151–168](../../console/src/lib/features/code-mode/PoolEditor.svelte#L151-L168) ·
[PoolEditor.svelte:225–240](../../console/src/lib/features/code-mode/PoolEditor.svelte#L225-L240) ·
[PoolEditor.svelte:263–271](../../console/src/lib/features/code-mode/PoolEditor.svelte#L263-L271) ·
[AccountEditor.svelte:154–169](../../console/src/lib/features/code-mode/accounts/AccountEditor.svelte#L154-L169) ·
[drafts.ts:27–38](../../console/src/lib/features/code-mode/drafts.ts#L27-L38)

### P21 · Individual model and account cells require horizontal panning

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)**

At 320 CSS px in Chromium, a display name of 100 lowercase `m` characters made the Model cell on `/models` 1,220 px wide. In `/code-mode/pools`, expanding the account count with the 73-character name from P20 produced a 612 px Accounts cell. Reading one name requires panning within the table. The [W3C reflow guidance](https://www.w3.org/WAI/WCAG22/Understanding/reflow.html) distinguishes the table’s two-dimensional layout from text in an individual cell.

Allow `overflow-wrap: anywhere` for the model display name and expanded account and key names. Temporary wrapping rules reduced the Model cell to 168 px and Accounts to 206 px. Check both the global and provider-scoped tables and ensure each name fits in the visible cell area while table scrolling remains available.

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

On `/provider-resources`, open **Create resource**, choose **Skill** and select a published route that supports it. The file picker says “4 MiB total.” Using a fixture route, Chromium sent a 5 MiB file to the intercepted request, while a 64 MiB file triggered “Uploads are limited to 64 MiB in this console.” The calculation includes metadata and per-file overhead. Both the creation drawer and **List and manage native resources** give the same hint for Skill and container file uploads. Users cannot tell which size to prepare.

Generate the hint and correction from the same effective limit. Explain that the total includes metadata and show any lower endpoint limit separately. Verify one-file and multi-file cases below and above the actual threshold. These measurements cover console validation only.

[ResourceDrawer.svelte:174–181](../../console/src/lib/features/resources/ResourceDrawer.svelte#L174-L181) ·
[ResourceDrawer.svelte:328–341](../../console/src/lib/features/resources/ResourceDrawer.svelte#L328-L341) ·
[ResourceDrawer.svelte:804–817](../../console/src/lib/features/resources/ResourceDrawer.svelte#L804-L817) ·
[NativeResourceFields.svelte:144–161](../../console/src/lib/features/resources/NativeResourceFields.svelte#L144-L161) ·
[nativeLifecycle.ts:54](../../console/src/lib/features/resources/nativeLifecycle.ts#L54) ·
[nativeLifecycle.ts:184–197](../../console/src/lib/features/resources/nativeLifecycle.ts#L184-L197) ·
[nativeLifecycle.test.ts:97–109](../../console/src/lib/features/resources/nativeLifecycle.test.ts#L97-L109)

### P24 · Billing import leaves mandatory fields indistinguishable from optional ones

**[SC 3.3.2 Labels or Instructions (A)](https://www.w3.org/TR/WCAG22/#labels-or-instructions)**

In a supported provider’s **Settings → Billing, commitments & credential pool → Billing import** form, compare Azure’s mandatory Container with the optional Storage directory prefix. Both have plain labels with no required state or general instruction. In Chromium with an Azure fixture, **Create import** with both blank flagged Container and left the prefix valid. The source also requires Bedrock report fields, Vertex billing and export IDs, and credentials that vary with authentication mode and whether an import already exists. Users have to submit to learn which values can be omitted.

Derive visible and programmatic requirements from the same conditions as the validator. Add the required marker legend and explain when an existing credential can be retained. Check create and edit modes for each billing source, including credential replacement.

[ProviderDetail.svelte:138–153](../../console/src/lib/features/providers/ProviderDetail.svelte#L138-L153) ·
[BillingImportSection.svelte:80–85](../../console/src/lib/features/providers/billing/BillingImportSection.svelte#L80-L85) ·
[BillingImportFields.svelte:52–97](../../console/src/lib/features/providers/billing/BillingImportFields.svelte#L52-L97) ·
[BillingImportFields.svelte:101–131](../../console/src/lib/features/providers/billing/BillingImportFields.svelte#L101-L131) ·
[BillingImportFields.svelte:133–175](../../console/src/lib/features/providers/billing/BillingImportFields.svelte#L133-L175) ·
[billingImportForm.ts:148–206](../../console/src/lib/features/providers/billing/billingImportForm.ts#L148-L206)

### P25 · Loading retrieval targets interrupts typing in Target ID

**[SC 3.2.2 On Input (A)](https://www.w3.org/TR/WCAG22/#on-input)**

On `/provider-resources/retrieval-bindings`, choose **Add binding**. Delay the route lookup by about 1.4 seconds, select a route with targets and Tab to **Target ID**. Type `be` before the response and `tail` after it. In Chromium, the response replaced the focused textbox with a select and moved focus to `body`. The select included the partial `be` as an option and passed native required-field validation even though the response contained no such target. The remaining keystrokes never reached the field. The loading hint gives no warning that choosing a route can take focus away during entry.

Keep an editable combobox mounted while suggestions arrive, or leave manual entry active until the user explicitly switches to the list. Test a fast lookup, a delayed lookup and a failed lookup. Verify focus and the full typed value survive, and flag an unmatched value before saving if the route requires a listed target.

[RetrievalBindings.svelte:152–171](../../console/src/lib/features/resources/RetrievalBindings.svelte#L152-L171) ·
[RetrievalBindingFields.svelte:32–50](../../console/src/lib/features/resources/RetrievalBindingFields.svelte#L32-L50) ·
[RetrievalBindingFields.svelte:150–175](../../console/src/lib/features/resources/RetrievalBindingFields.svelte#L150-L175)

### P26 · Arrowing through resource choices opens a discard dialog without warning

**[SC 3.2.2 On Input (A)](https://www.w3.org/TR/WCAG22/#on-input)**

On `/provider-resources`, open **Create resource**, edit the managed agent Description and return to **Resource family**. With native operations available, press Arrow Down on the closed select. In Chromium the value changed to Fine tuning and focus immediately moved to **Cancel** in the **Discard unsaved changes?** dialog. Escape restored the original selection, focus and draft. The picker gives no advance warning. A keyboard user browsing options must dismiss a modal to continue. The native request drawer shares the same handler for family and action changes. The resource action radios have an equivalent confirmation path.

Retain the discard safeguard. Give users an explicit **Apply** action before replacing a draft, or explain the confirmation before each affected control, as in [W3C technique G13](https://www.w3.org/WAI/WCAG22/Techniques/general/G13). Retest modified and untouched drafts. Check that cancellation restores the previous choice, focus and input.

[ResourceDrawer.svelte:72–77](../../console/src/lib/features/resources/ResourceDrawer.svelte#L72-L77) ·
[ResourceDrawer.svelte:680–695](../../console/src/lib/features/resources/ResourceDrawer.svelte#L680-L695) ·
[requestSelection.ts:5–22](../../console/src/lib/features/resources/requestSelection.ts#L5-L22) ·
[NativeResources.svelte:237–261](../../console/src/lib/features/resources/NativeResources.svelte#L237-L261) ·
[ResourceDrawer.svelte:253–263](../../console/src/lib/features/resources/ResourceDrawer.svelte#L253-L263) ·
[ResourceDrawer.svelte:491–502](../../console/src/lib/features/resources/ResourceDrawer.svelte#L491-L502)

### P27 · Resource ID errors omit the required format

**[SC 3.3.3 Error Suggestion (AA)](https://www.w3.org/TR/WCAG22/#error-suggestion)**

On `/provider-resources`, choose **More provider resource actions → List and manage agents**. Fill the key in a test session, expand **Create or manage an agent by ID**, enter `agent_resource_191` and select **Inspect agent**. Chromium showed “Enter a gateway agent resource ID.” The prefix matches the placeholder. The validator also requires exactly 32 hexadecimal digits after the final underscore, a rule the user cannot infer from this message. Native resource and parent IDs use the same check.

Explain the prefix, length and allowed characters for the specific kind and direct users to the inventory ID. Retest short IDs, a wrong prefix and a non-hexadecimal character. Verify a correctly formatted ID passes the local check using an intercepted request.

[AgentResources.svelte:175–189](../../console/src/lib/features/resources/AgentResources.svelte#L175-L189) ·
[lifecycle.ts:50–52](../../console/src/lib/features/resources/lifecycle.ts#L50-L52) ·
[lifecycle.ts:155–156](../../console/src/lib/features/resources/lifecycle.ts#L155-L156) ·
[NativeResourceFields.svelte:82–99](../../console/src/lib/features/resources/NativeResourceFields.svelte#L82-L99) ·
[nativeLifecycle.ts:131–148](../../console/src/lib/features/resources/nativeLifecycle.ts#L131-L148) ·
[ResourceDrawer.svelte:773–781](../../console/src/lib/features/resources/ResourceDrawer.svelte#L773-L781)

### P28 · The resource drawer leaves the mandatory inference key unmarked

**[SC 3.3.2 Labels or Instructions (A)](https://www.w3.org/TR/WCAG22/#labels-or-instructions)**

In a fresh session, open **Create resource** on `/provider-resources`, choose **Skill**, pick an eligible route and attach a small file. The drawer marks the route and files as required. The Inference API key field explains session storage but gives no required indication. In Chromium **Create resource** stayed disabled until the key was filled. Users who completed every marked field receive no explanation of the remaining prerequisite.

Mark the shared key input as required, explain the marker and associate a short instruction with the input. See [W3C technique H90](https://www.w3.org/WAI/WCAG22/Techniques/html/H90). Verify that the requirement is visible and exposed to assistive technology in the creation and API request drawers. Clear a saved key and check that users can identify what is blocking submission.

[ResourceCredential.svelte:9–42](../../console/src/lib/features/resources/ResourceCredential.svelte#L9-L42) ·
[ResourceDrawer.svelte:186–188](../../console/src/lib/features/resources/ResourceDrawer.svelte#L186-L188) ·
[ResourceDrawer.svelte:487–489](../../console/src/lib/features/resources/ResourceDrawer.svelte#L487-L489) ·
[ResourceDrawer.svelte:763–771](../../console/src/lib/features/resources/ResourceDrawer.svelte#L763-L771) ·
[ResourceDrawer.svelte:804–817](../../console/src/lib/features/resources/ResourceDrawer.svelte#L804-L817) ·
[ResourceDrawer.svelte:844–855](../../console/src/lib/features/resources/ResourceDrawer.svelte#L844-L855) ·
[NativeResources.svelte:262–277](../../console/src/lib/features/resources/NativeResources.svelte#L262-L277) ·
[NativeResourceFields.svelte:166–169](../../console/src/lib/features/resources/NativeResourceFields.svelte#L166-L169)

### P29 · Code Mode budget instructions omit the minimum of one cap

**[SC 3.3.2 Labels or Instructions (A)](https://www.w3.org/TR/WCAG22/#labels-or-instructions)**

Open **Create budget** on `/code-mode/budgets`. The two empty inputs say “No daily cap” and “No monthly cap”. Neither has a required marker and the scope instructions do not explain the relationship. In Chromium, Save with both empty produced “Set at least one daily or monthly token limit.” Users can only discover that combination is prohibited after submitting.

Group the two controls under a legend explaining that at least one positive whole-number cap is required. Keep each field individually optional. See [W3C technique G184](https://www.w3.org/WAI/WCAG22/Techniques/general/G184). Verify the instruction precedes the inputs, both empty produces the same rule, and either cap alone passes validation.

[BudgetEditor.svelte:64–72](../../console/src/lib/features/code-mode/BudgetEditor.svelte#L64-L72) ·
[BudgetEditor.svelte:90–106](../../console/src/lib/features/code-mode/BudgetEditor.svelte#L90-L106) ·
[drafts.ts:67–75](../../console/src/lib/features/code-mode/drafts.ts#L67-L75) ·
[drafts.ts:124–137](../../console/src/lib/features/code-mode/drafts.ts#L124-L137)

### P30 · Repeated retry controls lose their failure category

**[SC 1.3.1 Info and Relationships (A)](https://www.w3.org/TR/WCAG22/#info-and-relationships)**

On `/routes/new`, expand **Failover, retries & timeouts** and enable **Connection failures** and **Timeouts**. The grid visually groups each category with its settings. Chromium exposed a single “Retries on the same target” group containing two sets of identically named Retries, Base backoff, Maximum backoff and Honor Retry-After controls. Only the enabling checkboxes have the category names. Users navigating directly between spinbuttons cannot tell which rule they are editing.

Give each set a group name that includes its retry category, or include that category in each label. [W3C technique H71](https://www.w3.org/WAI/WCAG22/Techniques/html/H71) illustrates grouping with a fieldset and legend. Check that each backoff value can be attributed to the correct category when two or more rules are enabled and after an earlier rule is removed.

[routeBehavior.ts:20–27](../../console/src/lib/features/routes/drafts/routeBehavior.ts#L20-L27) ·
[RouteResilienceEditor.svelte:257–304](../../console/src/lib/features/routes/drafts/RouteResilienceEditor.svelte#L257-L304) ·
[RouteResilienceEditor.svelte:507–516](../../console/src/lib/features/routes/drafts/RouteResilienceEditor.svelte#L507-L516)

### P31 · Skill upload errors omit the reserved metadata key

**[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)** · **[SC 3.3.3 Error Suggestion (AA)](https://www.w3.org/TR/WCAG22/#error-suggestion)**

On `/provider-resources`, choose **Create resource → Skill**, supply the key and route and attach a small file. Under **Multipart text fields** add `display_title` with value `My skill` and `file` with value `readme`. Submit. Chromium kept focus on Create resource and marked neither row invalid. The alert advised using string fields and the file picker. Both values are strings and a file is already attached. The validator rejects the reserved names `file` and `files[]` but omits the name, row and restriction, leaving users with no way to locate the problem from the alert.

Report the specific reserved key and row, explain that the file picker sets it, and suggest removing that metadata row or choosing a different field name. Link the message to the key input. Verify both reserved names in different rows and check a non-string JSON value gets its own correction.

[ResourceDrawer.svelte:793–817](../../console/src/lib/features/resources/ResourceDrawer.svelte#L793-L817) ·
[KeyValueField.svelte:137–167](../../console/src/lib/components/KeyValueField.svelte#L137-L167) ·
[nativeLifecycle.ts:198–208](../../console/src/lib/features/resources/nativeLifecycle.ts#L198-L208) ·
[ResourceDrawer.svelte:328–341](../../console/src/lib/features/resources/ResourceDrawer.svelte#L328-L341) ·
[ResourceDrawer.svelte:864–867](../../console/src/lib/features/resources/ResourceDrawer.svelte#L864-L867) ·
[NativeResourceFields.svelte:120–132](../../console/src/lib/features/resources/NativeResourceFields.svelte#L120-L132)

### P32 · A long project option widens every Code Mode page

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)**

Open `/code-mode` with at least two project memberships at 320 CSS px. Give an unselected project the name `Research engineering development and maintenance tools`, within the 100-character form limit. In Chromium the Project select measured 481 px wide and the document measured 497 px. The select takes its width from the options and enlarges the grid column. Users must pan to reach its right edge on Routes, Accounts, Pools, Budgets and Activity. This occurs independently of the Activity view control in P04.

Set the grid track to `minmax(0, 1fr)` and constrain the select to `max-width: 100%` with a shrinkable minimum, following [W3C technique C38](https://www.w3.org/WAI/WCAG22/Techniques/css/C38). These overrides restored all five pages to 320 px. Retest with the long option selected and unselected and ensure the full name is readable in the picker.

[ProjectsPage.svelte:83–88](../../console/src/lib/features/access/projects/ProjectsPage.svelte#L83-L88) ·
[CodeModeLayout.svelte:112–129](../../console/src/lib/features/code-mode/CodeModeLayout.svelte#L112-L129) ·
[CodeModeLayout.svelte:134–157](../../console/src/lib/features/code-mode/CodeModeLayout.svelte#L134-L157)

### P33 · Sticky provider actions hide focused controls with increased text spacing

**[SC 2.4.11 Focus Not Obscured (Minimum) (AA)](https://www.w3.org/TR/WCAG22/#focus-not-obscured-minimum)**

At 320 × 256 CSS px, apply the [W3C text spacing settings](https://www.w3.org/TR/WCAG22/#text-spacing) together. Use line height 1.5, letter spacing 0.12 em and word spacing 0.16 em on body descendants, plus 2 em bottom margins on paragraphs. In Chromium, Tab from **Models** to **Provider name** on the Settings page of an active provider with editing permission. The input occupied y=102–146, entirely beneath the three stacked actions at y=83–256. On `/providers/new` with OpenAI, Tab from **API key** to **Advanced settings**. The summary occupied y=124–168 beneath the bar at y=123–256. After scrolling settled, hit testing across each control found the bar or its buttons at every point. Users cannot see which control will receive their keystrokes.

Let the buttons scroll with the form when space is tight, as in [W3C technique C34](https://www.w3.org/WAI/WCAG22/Techniques/css/C34). Static positioning exposed both controls. The fixed 5.5 rem bottom allowance is smaller than either wrapped bar. Retest Tab and Shift+Tab with default and adjusted spacing and with all available actions.

[ProviderConnectionFields.svelte:94–102](../../console/src/lib/features/providers/configuration/ProviderConnectionFields.svelte#L94-L102) ·
[ProviderConfigurationSection.svelte:86–92](../../console/src/lib/features/providers/configuration/ProviderConfigurationSection.svelte#L86-L92) ·
[ProviderActivationControls.svelte:45–81](../../console/src/lib/features/providers/ProviderActivationControls.svelte#L45-L81) ·
[ProviderConnectorForm.svelte:103–121](../../console/src/lib/features/providers/configuration/ProviderConnectorForm.svelte#L103-L121) ·
[ProviderConnectorForm.svelte:171–183](../../console/src/lib/features/providers/configuration/ProviderConnectorForm.svelte#L171-L183) ·
[FormActions.svelte:26–32](../../console/src/lib/components/FormActions.svelte#L26-L32) ·
[controls.css:489–520](../../console/src/styles/controls.css#L489-L520) ·
[base.css:85–87](../../console/src/styles/base.css#L85-L87) ·
[tokens.css:71](../../console/src/styles/tokens.css#L71)

### P34 · The new credential form tells users to retain a nonexistent secret

**[SC 3.3.2 Labels or Instructions (A)](https://www.w3.org/TR/WCAG22/#labels-or-instructions)**

On `/providers/[providerId]` with API key authentication, open **Billing, commitments & credential pool → Add credential**. The Credential field says “Leave blank to retain the stored secret” even for a new slot. Name the slot, leave it enabled and select **Save credential** with the PUT intercepted. Chromium sent both the credential and version ID as `null`. The server code retains a credential only for an existing slot. A new empty slot can be staged, but it blocks activation while enabled. Following the hint leaves users unable to publish the provider.

Show the retention hint only for a slot with a stored credential. Explain when a secret or external reference is needed for activation and how to stage an incomplete slot. Test new and existing slots, enabled and disabled, with and without stored secrets. Verify the advice matches both staging and activation rules for each authentication mode.

[CredentialSlotForm.svelte:53–79](../../console/src/lib/features/providers/credentials/CredentialSlotForm.svelte#L53-L79) ·
[credentialSlotDraft.ts:8–15](../../console/src/lib/features/providers/credentials/credentialSlotDraft.ts#L8-L15) ·
[ProviderCredentialPool.svelte:89–106](../../console/src/lib/features/providers/credentials/ProviderCredentialPool.svelte#L89-L106) ·
[ProviderCredentialPool.svelte:111–134](../../console/src/lib/features/providers/credentials/ProviderCredentialPool.svelte#L111-L134) ·
[slot_writes.go:167–183](../../internal/providers/slot_writes.go#L167-L183) ·
[slot_writes.go:194–223](../../internal/providers/slot_writes.go#L194-L223) ·
[document.go:122](../../internal/providers/connection/document.go#L122) ·
[hosting.go:156–163](../../internal/connectors/hosting.go#L156-L163) ·
[activation.go:122–132](../../internal/providers/activation.go#L122-L132)

## Other observed risks

### P08 · Provider setup discards health policy errors returned by the API

**[SC 3.3.1 Error Identification (A)](https://www.w3.org/TR/WCAG22/#error-identification)**

In `/providers/new`, edit **Advanced settings → Health and failover** and submit. A simulated HTTP 400 containing only a field error on `configuration.options.health_policy.failure_threshold` for a locally valid value left no error text or invalid control in Chromium. The shared action suppresses the summary for mapped fields, but the wizard passes only the profile error to the nested editor. This is conditional on a server-only rejection. The current [client checks](../../console/src/lib/features/settings/validation.ts#L41-L114) and [server limits](../../internal/routing/health.go#L179-L221) normally agree. The [local editor](../../console/src/lib/features/providers/configuration/ProviderHealthPolicyEditor.svelte#L76-L84) can display its own checks and [mapped field errors](../../console/src/lib/features/providers/configuration/ProviderHealthPolicyEditor.svelte#L116-L140). The injected rejection isolates the error path. No ordinary out-of-range value was shown to bypass those checks.

Forward the full error map, open both enclosing disclosures on health errors and retain a summary for any error without a rendered control. Stub each mapped field in turn and verify the corresponding input receives its message and focus.

[connectionValidation.ts:106–130](../../console/src/lib/features/providers/wizard/connectionValidation.ts#L106-L130) ·
[operation.svelte.ts:28–47](../../console/src/lib/features/providers/wizard/operation.svelte.ts#L28-L47) ·
[action.svelte.ts:26–29](../../console/src/lib/editing/action.svelte.ts#L26-L29) ·
[ProviderConnectorForm.svelte:117–128](../../console/src/lib/features/providers/configuration/ProviderConnectorForm.svelte#L117-L128) ·
[ProviderConnectorForm.svelte:160–168](../../console/src/lib/features/providers/configuration/ProviderConnectorForm.svelte#L160-L168) ·
[ProviderProfileEditor.svelte:62–72](../../console/src/lib/features/providers/configuration/ProviderProfileEditor.svelte#L62-L72) ·
[ProviderProfileEditor.svelte:179–181](../../console/src/lib/features/providers/configuration/ProviderProfileEditor.svelte#L179-L181)

## Resolved since the previous audit

| ID | WCAG 2.2 | Evidence and regression check |
| --- | --- | --- |
| P04 | [1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow) | On `/code-mode/activity`, the [Activity view options](../../console/src/lib/features/code-mode/diagnostics/CodeDiagnostics.svelte#L225-L239) now [wrap at narrow widths](../../console/src/lib/components/SegmentedRadioGroup.svelte#L123-L139). At 320 CSS px in Chromium the document measured 320 px, down from 451 px. Retest every option and both [filter actions](../../console/src/lib/features/code-mode/diagnostics/CodeDiagnosticFilters.svelte#L50-L77) without horizontal panning. |
