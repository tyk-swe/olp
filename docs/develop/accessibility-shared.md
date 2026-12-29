# Keyboard navigation, shared controls and layout

[Audit scope, priorities and coverage](accessibility.md)

## Level A and AA findings

### S01 · Sticky SAML actions cover the focused metadata field

**[SC 2.4.11 Focus Not Obscured (Minimum) (AA)](https://www.w3.org/TR/WCAG22/#focus-not-obscured-minimum)**

Visit `/identity/sso` at 320 × 640 with an unconfigured SAML provider. Tab through the form from the beginning of `main`, leaving Metadata URL empty. After that input, **Identity provider metadata XML** receives focus. In Chromium the textarea starts at y=523 and in WebKit at y=542. The opaque action bar covers y=519–640. The remainder is below the viewport. A keyboard user sees no part of the focused control. Firefox scrolled it clear.

The two actions wrap to a 121 px bar while the page reserves 5.5 rem (88 px at default size). Let the bar scroll normally when it wraps, or measure its actual height and keep focused fields clear of it. In a Chromium trial, static positioning brought the field back into view at y=466. Retest Tab and Shift+Tab with one and two rows of actions. Check that the focused field itself is visible.

[SAMLConfigurationPanel.svelte:114–132](../../console/src/lib/features/identity/saml/SAMLConfigurationPanel.svelte#L114-L132) ·
[SAMLConfigurationPanel.svelte:205–213](../../console/src/lib/features/identity/saml/SAMLConfigurationPanel.svelte#L205-L213) ·
[FormActions.svelte:25–31](../../console/src/lib/components/FormActions.svelte#L25-L31) ·
[controls.css:445–475](../../console/src/styles/controls.css#L445-L475) ·
[base.css:85–87](../../console/src/styles/base.css#L85-L87) ·
[tokens.css:71](../../console/src/styles/tokens.css#L71)

### S02 · Filtering search leaves the active result far above the visible list

**[SC 2.4.7 Focus Visible (AA)](https://www.w3.org/TR/WCAG22/#focus-visible)**

With the owner account at 1280 × 768, press Ctrl+K, Up Arrow to wrap to the last result, then type `a`. In all three engines, the outlined **Add a provider** option moved to y=−1458 while the visible list started at y=172. Enter still opens that unseen option. The input keeps its ring, but the [active descendant treated as focused](https://www.w3.org/TR/wai-aria-1.2/#managingfocus) has no visible indicator.

The arrow handler scrolls, while typing, clearing and changing scope reset the cursor without revealing the new active descendant. After rendering keyboard or search changes, scroll the active option into the results viewport. Avoid pulling a pointer user's scroll position back on hover. Calling `scrollIntoView({ block: 'nearest' })` on the new selection restored it to y=172. Repeat with delayed entity results and check that the highlighted row, `aria-activedescendant` and Enter destination agree. The [W3C combobox example](https://www.w3.org/WAI/ARIA/apg/patterns/combobox/examples/combobox-autocomplete-list/) explains why authors must manage this scroll.

[CommandPalette.svelte:170–171](../../console/src/lib/shell/CommandPalette.svelte#L170-L171) ·
[CommandPalette.svelte:190–215](../../console/src/lib/shell/CommandPalette.svelte#L190-L215) ·
[CommandPalette.svelte:236–244](../../console/src/lib/shell/CommandPalette.svelte#L236-L244) ·
[CommandPalette.svelte:272–289](../../console/src/lib/shell/CommandPalette.svelte#L272-L289) ·
[CommandPalette.svelte:463–469](../../console/src/lib/shell/CommandPalette.svelte#L463-L469)

### S03 · Search at high zoom leaves less than one line for results

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)**

Open console search at 320 × 256 CSS px, equivalent to a 1280 × 1024 viewport at 400% zoom. Chromium, Firefox and WebKit gave the list 16 px of height. The first 38 px option started below its lower edge. After Down Arrow, Chromium showed only 8 px of the 21 px “Create a route” text. Page Up and Page Down left it clipped. At this width users lose the ability to read the option they are about to open. The dialog reserves 6 rem of vertical space outside it, hides overflow and lets the hint footer wrap inside it.

![The search dialog at 320 by 256 shows the scope row and shortcut hints, but no complete result.](../images/accessibility-search.png)

Use the available viewport height on short screens. Collapse the shortcut hints, keep a complete result visible and let the dialog scroll if its fixed sections would otherwise consume the list. A browser trial using half-rem outer margins, a nonshrinking scope row and no footer produced an 83 px results area. Verify the first, middle and last options are readable and operable with keyboard and pointer at this size.

[CommandPalette.svelte:323–356](../../console/src/lib/shell/CommandPalette.svelte#L323-L356) ·
[CommandPalette.svelte:426–437](../../console/src/lib/shell/CommandPalette.svelte#L426-L437) ·
[CommandPalette.svelte:463–483](../../console/src/lib/shell/CommandPalette.svelte#L463-L483) ·
[CommandPalette.svelte:516–526](../../console/src/lib/shell/CommandPalette.svelte#L516-L526)

### S04 · Open menus keep their old coordinates when the viewport shrinks

**[SC 2.4.7 Focus Visible (AA)](https://www.w3.org/TR/WCAG22/#focus-visible)**

On `/keys` at 1280 × 720, use Enter on **Actions for** a key. Leave the menu open, narrow the viewport to 320 px, then press Tab. All three browsers moved focus to **Usage** outside the viewport. In Chromium the fixed menu still started at x=1010 and the link at x=1017. The page cannot scroll to those coordinates. On `/audit`, open a raw action value before resizing. The next Tab focused its Copy button at x=568 in Chromium, off the 320 px page.

Reposition on viewport and anchor changes or close and restore focus to a visible trigger when the anchor disappears. Clamp both axes, limit panel height and allow internal scrolling. Verify every menu item and the popover Copy button remain visible on focus after resizing, rotating or zooming with the panel open.

[Menu.svelte:11–21](../../console/src/lib/components/Menu.svelte#L11-L21) ·
[Menu.svelte:36–57](../../console/src/lib/components/Menu.svelte#L36-L57) ·
[ApiKeyTable.svelte:202–226](../../console/src/lib/features/access/api-keys/ApiKeyTable.svelte#L202-L226) ·
[InfoPopover.svelte:57–67](../../console/src/lib/components/InfoPopover.svelte#L57-L67) ·
[InfoPopover.svelte:140–150](../../console/src/lib/components/InfoPopover.svelte#L140-L150)

### S05 · Hover details disappear during a slow crossing

**[SC 1.4.13 Content on Hover or Focus (AA)](https://www.w3.org/TR/WCAG22/#content-on-hover-or-focus)**

On `/audit`, hover a raw action without clicking. Move slowly from the button toward its details. At 3 px beyond the button, pause for 220 ms and continue into the panel. In all three engines the panel vanished. A 6 px gap starts a 150 ms dismissal timer before the pointer can reach the content. This especially affects magnifier users who follow the pointer to read or copy the raw value.

Make the hover area continuous above and below the trigger, including when the panel flips. A transparent bridge across the gap kept it open during a 600 ms pause in Chromium. Verify slow and diagonal crossings in both directions, Escape dismissal, click-to-pin and keyboard access to Copy. A longer timeout alone still imposes a speed requirement.

[InfoPopover.svelte:57–67](../../console/src/lib/components/InfoPopover.svelte#L57-L67) ·
[InfoPopover.svelte:100–109](../../console/src/lib/components/InfoPopover.svelte#L100-L109) ·
[InfoPopover.svelte:122–139](../../console/src/lib/components/InfoPopover.svelte#L122-L139) ·
[InfoPopover.svelte:176–199](../../console/src/lib/components/InfoPopover.svelte#L176-L199) ·
[TruncatedValue.svelte:32–37](../../console/src/lib/components/TruncatedValue.svelte#L32-L37) ·
[AuditPage.svelte:265–272](../../console/src/lib/features/access/audit/AuditPage.svelte#L265-L272)

### S07 · The entity picker accepts a choice before the user can see it

**[SC 2.4.7 Focus Visible (AA)](https://www.w3.org/TR/WCAG22/#focus-visible)**

In the desktop audit log, focus **Action**, press Up Arrow to reach the last of 86 options, then type `a`. Chromium highlighted the first match at y=−3135 while the list occupied y=200–440. The same problem occurs on initial focus. At 320 × 640, Tab from the start of the media jobs filters to **Provider**. The active option began at y=649, entirely below the viewport. Enter committed that unseen provider. At 320 × 256 the audit Action picker also opened below the screen.

Only the arrow handlers routinely reveal the active option. After opening, filtering, loading or toggling a selection, wait for rendering and reveal the active descendant within both the list and the viewport. Place the popup above the input when necessary and reserve room for the focused field. Retest keyboard selection after network delay, with one match, many matches and a previously selected value.

[EntityPicker.svelte:155–163](../../console/src/lib/components/EntityPicker.svelte#L155-L163) ·
[EntityPicker.svelte:246–256](../../console/src/lib/components/EntityPicker.svelte#L246-L256) ·
[EntityPicker.svelte:286–305](../../console/src/lib/components/EntityPicker.svelte#L286-L305) ·
[EntityPicker.svelte:343–364](../../console/src/lib/components/EntityPicker.svelte#L343-L364) ·
[EntityPicker.svelte:374–405](../../console/src/lib/components/EntityPicker.svelte#L374-L405) ·
[EntityPicker.svelte:530–535](../../console/src/lib/components/EntityPicker.svelte#L530-L535) ·
[EntityPicker.svelte:834–853](../../console/src/lib/components/EntityPicker.svelte#L834-L853) ·
[AuditPage.svelte:148–159](../../console/src/lib/features/access/audit/AuditPage.svelte#L148-L159) ·
[AsyncJobList.svelte:101–114](../../console/src/lib/components/AsyncJobList.svelte#L101-L114)

### S08 · Dialog notifications are invisible to the accessibility tree

**[SC 4.1.3 Status Messages (AA)](https://www.w3.org/TR/WCAG22/#status-messages)**

In Playground, load a saved prompt and choose **Save to prompt library**. With a fixture returning HTTP 412 on **Update draft**, choose **Reload latest version**. The dialog stays open. A toast reports that the latest version loaded and edits were preserved. Chromium's accessibility tree excluded both the visible toast and its live-region copy, reporting `activeModalDialog` as the reason. It also excluded Dismiss. Checking only the DOM would miss this. Saving guardrail check and policy drafts uses the same notification path while their dialogs stay open.

The root announcers are siblings of the modal. Raising a popover visually does not undo modal inertness. Mount the status region and any actions inside the active dialog, or render that feedback inline there. Route a message to one live region only. Verify the message is present in the platform accessibility tree while the dialog remains open, is announced once without moving focus and can be dismissed from the keyboard.

[src/routes/+layout.svelte:43–48](../../console/src/routes/+layout.svelte#L43-L48) ·
[Dialog.svelte:48–53](../../console/src/lib/components/Dialog.svelte#L48-L53) ·
[Toaster.svelte:39–53](../../console/src/lib/components/Toaster.svelte#L39-L53) ·
[Toaster.svelte:95–109](../../console/src/lib/components/Toaster.svelte#L95-L109) ·
[PlaygroundSavePromptDialog.svelte:83–94](../../console/src/lib/features/playground/PlaygroundSavePromptDialog.svelte#L83-L94) ·
[GuardrailDefinitionDialog.svelte:202–211](../../console/src/lib/features/guardrails/GuardrailDefinitionDialog.svelte#L202-L211) ·
[GuardrailPolicyDialog.svelte:86–96](../../console/src/lib/features/guardrails/GuardrailPolicyDialog.svelte#L86-L96)

### S09 · The only visual cue for some links has insufficient contrast

**[SC 1.4.11 Non-text Contrast (AA)](https://www.w3.org/TR/WCAG22/#non-text-contrast)**

On a request detail page, inspect the provider name on an attempt before hovering. In Chromium the link and enclosing text share color and weight. The custom underline is the only link cue. Its computed contrast against the card was **1.67:1** in light mode (`#c8c8c8` on `#ffffff`) and **1.99:1** in dark mode (`#494949` on `#171717`). The [W3C underline example, figure 41](https://www.w3.org/WAI/WCAG22/Understanding/non-text-contrast.html) applies the 3:1 threshold to this cue. Provider table and health links reuse the same faint decoration. Check the surrounding context before classifying every use as a failure.

Use `currentColor` for the default underline or a dedicated token reaching at least 3:1 on each adjacent surface. Keep a visible cue before hover. Check both themes and focused, hovered and selected row backgrounds without darkening decorative dividers globally.

[EntityLink.svelte:41–53](../../console/src/lib/components/EntityLink.svelte#L41-L53) ·
[EntityLink.svelte:98–115](../../console/src/lib/components/EntityLink.svelte#L98-L115) ·
[AttemptCard.svelte:38–43](../../console/src/lib/features/usage/history/AttemptCard.svelte#L38-L43) ·
[tokens.css:8–10](../../console/src/styles/tokens.css#L8-L10) ·
[tokens.css:16–23](../../console/src/styles/tokens.css#L16-L23) ·
[controls.css:137–151](../../console/src/styles/controls.css#L137-L151) ·
[ProviderList.svelte:108–115](../../console/src/lib/features/providers/ProviderList.svelte#L108-L115) ·
[ProviderHealthPanel.svelte:663–666](../../console/src/lib/features/health/ProviderHealthPanel.svelte#L663-L666)

### S10 · Selected mobile waterfall offsets narrowly miss text contrast

**[SC 1.4.3 Contrast (Minimum) (AA)](https://www.w3.org/TR/WCAG22/#contrast-minimum)**

Open a populated trace in dark mode at 390 CSS px. On the selected row, the 12 px regular offset text is `#949494` on `#2e2e2e`. Chromium and axe reproduced this on a trace fixture. The computed ratio is **4.4766:1**, below the 4.5:1 threshold for normal text. The visual offset counts even though the span is hidden from speech and the timing details can be opened separately. Run details share this renderer.

Use `--foreground-muted` for the selected offset, which yields **5.71:1** against that dark background. Recheck normal and error rows in each theme, moving selection between rows at and below the 48 rem breakpoint. Compare before rounding.

[WaterfallTimeline.svelte:221–229](../../console/src/lib/components/waterfall/WaterfallTimeline.svelte#L221-L229) ·
[WaterfallTimeline.svelte:325–333](../../console/src/lib/components/waterfall/WaterfallTimeline.svelte#L325-L333) ·
[WaterfallTimeline.svelte:532–542](../../console/src/lib/components/waterfall/WaterfallTimeline.svelte#L532-L542) ·
[WaterfallTimeline.svelte:555–565](../../console/src/lib/components/waterfall/WaterfallTimeline.svelte#L555-L565) ·
[tokens.css:13–19](../../console/src/styles/tokens.css#L13-L19) ·
[TraceWaterfallPage.svelte:139–148](../../console/src/lib/features/usage/traces/TraceWaterfallPage.svelte#L139-L148) ·
[RunDetailPage.svelte:225–230](../../console/src/lib/features/agents/activity/RunDetailPage.svelte#L225-L230)

### C01 · Empty entity pickers report an expanded popup with no listbox

**[SC 4.1.2 Name, Role, Value (A)](https://www.w3.org/TR/WCAG22/#name-role-value)**

On `/keys/new`, focus **Routes** and enter a string with no matches. Chromium and WebKit exposed an expanded combobox, “No matching options” and the manual entry button. There was no listbox to navigate and no `aria-controls` relationship. Chromium’s accessibility tree confirmed the expanded state, and axe reported `aria-required-attr`. The same markup occurs while loading with no options. A screen reader user is told a list is open even though arrow keys have no options to reach.

Follow the [W3C combobox requirements](https://www.w3.org/TR/wai-aria-1.2/#combobox). Use the actual listbox visibility for `aria-expanded`, keep a stable popup ID and link it with `aria-controls`. Keep loading, no-match text and manual entry separate from the option list. Verify that pending, empty and populated searches expose consistent states, and every active descendant resolves to an available option.

[EntityPicker.svelte:145–152](../../console/src/lib/components/EntityPicker.svelte#L145-L152) ·
[EntityPicker.svelte:517–539](../../console/src/lib/components/EntityPicker.svelte#L517-L539) ·
[EntityPicker.svelte:588–606](../../console/src/lib/components/EntityPicker.svelte#L588-L606) ·
[ApiKeyPolicyForm.svelte:211–230](../../console/src/lib/features/access/api-keys/ApiKeyPolicyForm.svelte#L211-L230)

### C02 · Console search reports a count while hiding the pending search

**[SC 4.1.3 Status Messages (AA)](https://www.w3.org/TR/WCAG22/#status-messages)**

Open console search with Ctrl+K, leave **All** selected and type `key`. With one delayed route response, Chromium and WebKit visibly showed “Searching…” alongside four matches. The pending indicator was hidden from assistive technology, the input had no busy state and the live region said only “4 results”. A user may treat a partial list as final. In the local Chromium run without response interception, “Searching…” also persisted over four seconds after typing despite successful responses. On a subsequent unmatched query the live text still said “Searching…” at the same checkpoint.

Use one result status that distinguishes partial counts from settled results. Recompute it as each active query settles and ignore earlier query results when the search changes. Test a static match plus a delayed entity match, a delayed response adding no rows and a query with zero matches. The last update must convey completion even when the count stays the same.

[CommandPalette.svelte:37–66](../../console/src/lib/shell/CommandPalette.svelte#L37-L66) ·
[CommandPalette.svelte:155–171](../../console/src/lib/shell/CommandPalette.svelte#L155-L171) ·
[CommandPalette.svelte:230–251](../../console/src/lib/shell/CommandPalette.svelte#L230-L251) ·
[CommandPalette.svelte:303–335](../../console/src/lib/shell/CommandPalette.svelte#L303-L335)

### C03 · Kept notifications cover focused actions and put Dismiss above the viewport

**[SC 2.4.11 Focus Not Obscured (Minimum) (AA)](https://www.w3.org/TR/WCAG22/#focus-not-obscured-minimum)** · **[SC 2.4.7 Focus Visible (AA)](https://www.w3.org/TR/WCAG22/#focus-visible)**

Enable **Keep notifications open**, then open a saved prompt in `/agents/prompts`. At 320 × 256 CSS pixels in Chromium, load a revision into the draft twice using Enter, Tab and Shift+Tab to return to the trigger. Tab to the next revision’s **Inspect** button. With fixture revisions, the button occupied x=216–284 and y=102–146, entirely beneath a fixed notification occupying x=16–289 and y=62–147. Hit testing returned the notification across the button. The manual popover stays open on Escape.

At 320 × 640, nine such messages formed an 829 px stack with no internal scrolling. Tab reached the first two Dismiss buttons at y=−184 to −140 and y=−91 to −47. Users cannot see which notification they are dismissing.

Reserve space for persistent messages, or collapse the stack into a keyboard-accessible notification panel that leaves page focus visible. Constrain the panel to the viewport and scroll its own focused actions into view. Verify forward and backward keyboard traversal after two and nine messages, including over the page’s final controls.

[Sidebar.svelte:180–190](../../console/src/lib/shell/Sidebar.svelte#L180-L190) ·
[toasts.svelte.ts:57–64](../../console/src/lib/components/toasts.svelte.ts#L57-L64) ·
[Toaster.svelte:76–109](../../console/src/lib/components/Toaster.svelte#L76-L109) ·
[Toaster.svelte:111–158](../../console/src/lib/components/Toaster.svelte#L111-L158) ·
[PublicationEditor.svelte:138–151](../../console/src/lib/features/agents/publications/PublicationEditor.svelte#L138-L151) ·
[PublicationEditor.svelte:316–336](../../console/src/lib/features/agents/publications/PublicationEditor.svelte#L316-L336)

### V01 · Forced colors make selection and keyboard focus look identical

**[SC 2.4.7 Focus Visible (AA)](https://www.w3.org/TR/WCAG22/#focus-visible)**

In Chromium forced-colors emulation, tab from sidebar Search to the current Overview link. Also try the current profile link on `/settings/profile`, Summary on `/usage`, and All after opening search with Ctrl+K. The forced-colors rules permanently draw the same inset Highlight outline on the active item. They override the ordinary focus indication. With focus moved between adjacent items, each active item rendered identically with and without keyboard focus. Users cannot tell when Enter will activate it.

Use a persistent underline or marker for selection and reserve the outline for `:focus-visible`. A local style trial made the current link underlined and gave it a separate ring on Tab. Check forward and backward navigation with light and dark forced palettes. The current item should remain identifiable as focus enters and leaves.

[base.css:123–126](../../console/src/styles/base.css#L123-L126) ·
[Sidebar.svelte:77–89](../../console/src/lib/shell/Sidebar.svelte#L77-L89) ·
[Sidebar.svelte:165–179](../../console/src/lib/shell/Sidebar.svelte#L165-L179) ·
[Sidebar.svelte:420–426](../../console/src/lib/shell/Sidebar.svelte#L420-L426) ·
[Tabs.svelte:47–58](../../console/src/lib/components/Tabs.svelte#L47-L58) ·
[Tabs.svelte:168–180](../../console/src/lib/components/Tabs.svelte#L168-L180) ·
[CommandPalette.svelte:258–269](../../console/src/lib/shell/CommandPalette.svelte#L258-L269) ·
[CommandPalette.svelte:581–587](../../console/src/lib/shell/CommandPalette.svelte#L581-L587)

### V02 · Skip links and current navigation labels disappear in Chromium forced colors

**[SC 1.4.3 Contrast (Minimum) (AA)](https://www.w3.org/TR/WCAG22/#contrast-minimum)**

In Chromium 161 with forced colors, focus **Skip to setup** on the sign-in page or **Skip to main content** in the console. Both links showed a featureless block where the text should be. The current sidebar and profile labels also disappeared. The CSS reverses the Canvas and CanvasText system colors, and Chromium paints a [text backplate](https://www.w3.org/TR/css-color-adjust-1/#forced-colors-mode) matching the lettering. This rendered white on white in the light palette and black on black in the dark palette, despite contrasting computed colors on the parent. Firefox retained readable sidebar text.

The same issue hid step numbers in the provider and Code Mode wizards and an incomplete Overview checklist fixture. See [ProviderWizardRun.svelte:421–425](../../console/src/lib/features/providers/wizard/ProviderWizardRun.svelte#L421-L425), [CodeSetupWizard.svelte:405–410](../../console/src/lib/features/code-mode/setup/CodeSetupWizard.svelte#L405-L410) and [SetupChecklist.svelte:162–167](../../console/src/lib/features/overview/SetupChecklist.svelte#L162-L167).

**Current rendering and browser-only trial**

![The current Overview link is a blank rectangle in the Chromium light forced-color palette.](../images/accessibility-forced-colors.png)
![A temporary style override makes the Overview label readable and underlined with a separate focus outline.](../images/accessibility-forced-colors-trial.png)

In forced colors, use Canvas behind LinkText or CanvasText. Retain selection with a border or underline. A Chromium trial restored both the skip label and current link. Check rendered text at 4.5:1 or better in both palettes, including the step markers. This finding concerns the [author's color overrides](https://www.w3.org/WAI/WCAG22/Understanding/contrast-minimum.html), with the browser-specific rendering noted above.

[base.css:144–162](../../console/src/styles/base.css#L144-L162) ·
[base.css:222–245](../../console/src/styles/base.css#L222-L245) ·
[AppShell.svelte:67](../../console/src/lib/shell/AppShell.svelte#L67) ·
[SetupFrame.svelte:11](../../console/src/lib/shell/SetupFrame.svelte#L11) ·
[Sidebar.svelte:346–355](../../console/src/lib/shell/Sidebar.svelte#L346-L355)

### V03 · Forced colors erase pressed states in pricing, batch previews and traces

**[SC 1.4.11 Non-text Contrast (AA)](https://www.w3.org/TR/WCAG22/#non-text-contrast)**

On Price changes, add a window period, press a weekday and move focus away. In Chromium forced colors, the entire weekday strip rendered identically before and after toggling. With a batch fixture containing both files, switching to Error stream left its button visually unchanged. The application exposes `aria-pressed` but uses button color alone for the visible state. A user can save the wrong billing days or inspect the wrong file.

A trace fixture also produced identical selected and unselected row images in Chromium and Firefox. The selection relies on a surface fill and inset shadow, which disappear in forced colors. The agent run view reuses the same component at [RunDetailPage.svelte:223–235](../../console/src/lib/features/agents/activity/RunDetailPage.svelte#L223-L235).

Give pressed controls and selected rows a persistent checkmark or solid contrasting border, independent of keyboard focus. A temporary bold underline distinguished the chosen day. Toggle each state in both palettes and verify that its indicator remains visible at 3:1 or better against its surroundings after focus moves.

[PriceExtraFields.svelte:154–170](../../console/src/lib/features/usage/pricing/PriceExtraFields.svelte#L154-L170) ·
[BatchJobDetail.svelte:319–338](../../console/src/lib/features/batches/BatchJobDetail.svelte#L319-L338) ·
[controls.css:68–78](../../console/src/styles/controls.css#L68-L78) ·
[controls.css:550–553](../../console/src/styles/controls.css#L550-L553) ·
[WaterfallTimeline.svelte:133–165](../../console/src/lib/components/waterfall/WaterfallTimeline.svelte#L133-L165) ·
[WaterfallTimeline.svelte:325–334](../../console/src/lib/components/waterfall/WaterfallTimeline.svelte#L325-L334)

### V04 · Sticky drawer actions completely hide focused fields at larger font sizes

**[SC 2.4.11 Focus Not Obscured (Minimum) (AA)](https://www.w3.org/TR/WCAG22/#focus-not-obscured-minimum)**

At 512 × 320 CSS px in Firefox 162 with the browser default font doubled from 16 to 32 px, open **Code Mode → Create route manually** or **Prompt capture → New policy**. Tab to Route slug or Project. The content viewport began at y=136. The 241 px footer occupied y=79–320 before clipping and covered the full visible field width, x=37–476. The fields received focus at y=89–177 and 96–184 respectively. Hit tests found no exposed part of either control. A thin edge of the outline did not reveal the field.

Let actions scroll in normal flow when their height would crowd out the body. A local static-position trial exposed both fields. Verify Tab and Shift+Tab through every input and action with enlarged browser fonts and the footer wrapped onto multiple lines. This is a [focus obstruction](https://www.w3.org/WAI/WCAG22/Understanding/focus-not-obscured-minimum.html) finding. Ordinary page zoom with a 640 × 360 CSS viewport did not recreate this obstruction.

[Dialog.svelte:230–242](../../console/src/lib/components/Dialog.svelte#L230-L242) ·
[Dialog.svelte:275–285](../../console/src/lib/components/Dialog.svelte#L275-L285) ·
[controls.css:460–467](../../console/src/styles/controls.css#L460-L467) ·
[controls.css:478–481](../../console/src/styles/controls.css#L478-L481) ·
[ResourceEditorForm.svelte:126–150](../../console/src/lib/features/code-mode/ResourceEditorForm.svelte#L126-L150) ·
[RouteEditor.svelte:59–77](../../console/src/lib/features/code-mode/routes/RouteEditor.svelte#L59-L77) ·
[CapturePolicyDialog.svelte:148–165](../../console/src/lib/features/exports/CapturePolicyDialog.svelte#L148-L165) ·
[CapturePolicyDialog.svelte:303–310](../../console/src/lib/features/exports/CapturePolicyDialog.svelte#L303-L310)

## Other observed risks

### S06 · The active SDK can disappear at the edge of a radio group

**[SC 1.4.10 Reflow (AA)](https://www.w3.org/TR/WCAG22/#reflow)**

At 320 px, open **Connect** for an OpenAI-compatible generation route. Focus cURL and press Right Arrow four times. Chromium displayed only 24 px of the 109 px **Vercel AI SDK** label and WebKit displayed about 2 px. The snippet changed, but a user reading the updated code could not identify the selected SDK without a separate horizontal scroll. Focus goes to a transparent 1 px input at the start of the label.

The partial label is reproducible. How the [guidance for independently scrolling panels](https://www.w3.org/WAI/WCAG22/Understanding/reflow.html) applies to a row of separate choices needs review. A clipped label by itself does not show the whole focused target is obscured.

Allow text choices to wrap across rows at narrow widths, retaining their single native radio group and DOM order. A browser trial reduced the group's scroll width from 532 to 233 px, matching its available width. Check each option and its focus ring in both directions, including the shared Quickstart dialog. No choice should require horizontal panning to read.

[SegmentedRadioGroup.svelte:26–44](../../console/src/lib/components/SegmentedRadioGroup.svelte#L26-L44) ·
[SegmentedRadioGroup.svelte:58–87](../../console/src/lib/components/SegmentedRadioGroup.svelte#L58-L87) ·
[SegmentedRadioGroup.svelte:96–119](../../console/src/lib/components/SegmentedRadioGroup.svelte#L96-L119) ·
[ConnectQuickstart.svelte:71–81](../../console/src/lib/features/access/api-keys/ConnectQuickstart.svelte#L71-L81) ·
[RouteConnectDialog.svelte:14–22](../../console/src/lib/features/routes/drafts/RouteConnectDialog.svelte#L14-L22) ·
[OverviewQuickstartDialog.svelte:40–53](../../console/src/lib/features/overview/OverviewQuickstartDialog.svelte#L40-L53)

### S11 · Initial Tab can bypass the skip link

**[SC 2.4.1 Bypass Blocks (A)](https://www.w3.org/TR/WCAG22/#bypass-blocks)** · **[SC 2.4.3 Focus Order (A)](https://www.w3.org/TR/WCAG22/#focus-order)**

On a fresh Chromium load of `/providers` at desktop width, the first Tab went to **Models**, immediately after the current sidebar entry. On `/identity/sso` at 320 px it went to **Directory sync**, after the active section link. The document body was initially active in both cases. Firefox and WebKit reached the skip link first on Providers. The main landmark and headings still provide [other bypass mechanisms](https://www.w3.org/WAI/WCAG22/Understanding/bypass-blocks.html). Treat this as a keyboard usability risk.

Adjust the navigation container's scroll offsets directly when the active entry is outside it. Suppressing the two navigation `scrollIntoView` calls in a browser trial restored **Skip to main content** as the first Tab stop. Verify direct loads, client-side navigation, Enter on the skip link and the next Tab into the main content.

[AppShell.svelte:67](../../console/src/lib/shell/AppShell.svelte#L67) ·
[AppShell.svelte:122](../../console/src/lib/shell/AppShell.svelte#L122) ·
[Sidebar.svelte:68–73](../../console/src/lib/shell/Sidebar.svelte#L68-L73) ·
[Tabs.svelte:31–37](../../console/src/lib/components/Tabs.svelte#L31-L37)

### S12 · Different tasks share a generic page title

**[SC 2.4.2 Page Titled (A)](https://www.w3.org/TR/WCAG22/#page-titled)**

Compare the browser titles for listing, creating and editing API keys or providers. Each family keeps the same title through those operations. The route revisions screen says **Routes**, and job details reuse the batch or media list title. Live playground and Realtime trace also share a title. The broad topic is present, so identical titles alone do not establish a failure. They do make it difficult to find the intended editor or detail page among open tabs.

Pass the actual task or detail title to `PageTitle`, with a safe identifying name where appropriate. Avoid secret values. Verify `document.title` after a direct visit, client navigation, data load and Back. The [W3C guidance for single-page applications](https://www.w3.org/WAI/WCAG22/Understanding/page-titled.html) describes how to reflect a change of view.

[PageTitle.svelte:7–9](../../console/src/lib/shell/branding/PageTitle.svelte#L7-L9) ·
[ApiKeysPage.svelte:18](../../console/src/lib/features/access/api-keys/ApiKeysPage.svelte#L18) ·
[ApiKeyEditorPage.svelte:236](../../console/src/lib/features/access/api-keys/ApiKeyEditorPage.svelte#L236) ·
[routes/(console)/providers/+page.svelte:9](../../console/src/routes/(console)/providers/+page.svelte#L9) ·
[routes/(console)/providers/new/+page.svelte:6](../../console/src/routes/(console)/providers/new/+page.svelte#L6) ·
[routes/(console)/providers/[providerId]/+page.svelte:7](../../console/src/routes/(console)/providers/[providerId]/+page.svelte#L7) ·
[RouteRevisionHistory.svelte:96–98](../../console/src/lib/features/routes/revisions/RouteRevisionHistory.svelte#L96-L98) ·
[AsyncJobsPage.svelte:57–60](../../console/src/lib/components/AsyncJobsPage.svelte#L57-L60) ·
[BatchJobsPage.svelte:139–140](../../console/src/lib/features/batches/BatchJobsPage.svelte#L139-L140) ·
[MediaJobsPage.svelte:116–117](../../console/src/lib/features/media/MediaJobsPage.svelte#L116-L117) ·
[PlaygroundPage.svelte:58–65](../../console/src/lib/features/playground/PlaygroundPage.svelte#L58-L65)

## Optional Level AAA findings

These checks are separate from the A and AA findings.

### S13 · Session expiry loses an unfinished key policy

**[SC 2.2.5 Re-authenticating (AAA)](https://www.w3.org/TR/WCAG22/#re-authenticating)**

On `/keys/new`, enter a name, then trigger a protected read by focusing Routes. In a separate Chromium test session, clearing the cookies before that read simulated expiry. The server returned 401. Signing back in as the same owner restored the route but the name was empty. Losing a long policy is particularly costly for users who need more time to complete forms. The normal session lifetime is 24 hours and qualifies for the [SC 2.2.1 Timing Adjustable (A) 20-hour exception](https://www.w3.org/TR/WCAG22/#timing-adjustable).

Offer an in-place reauthentication flow that keeps the protected editor inaccessible until identity and permissions are revalidated. Restore the pending edit only for the same authorized principal. Keep secrets out of URLs and persistent client storage. Verify that expiry preserves the name for the returning owner, while explicit sign-out and changes of user or authority clear the draft.

[access/http.go:36](../../internal/access/http.go#L36) ·
[session/lifecycle.ts:471–495](../../console/src/lib/session/lifecycle.ts#L471-L495) ·
[routes/(console)/+layout.svelte:50–55](../../console/src/routes/(console)/+layout.svelte#L50-L55) ·
[routes/(console)/+layout.svelte:102–111](../../console/src/routes/(console)/+layout.svelte#L102-L111) ·
[LoginPage.svelte:47–66](../../console/src/lib/features/identity/login/LoginPage.svelte#L47-L66) ·
[ApiKeyPolicyForm.svelte:111](../../console/src/lib/features/access/api-keys/ApiKeyPolicyForm.svelte#L111) ·
[ApiKeyPolicyForm.svelte:176](../../console/src/lib/features/access/api-keys/ApiKeyPolicyForm.svelte#L176)

### S14 · Common desktop actions fall below the enhanced target size

**[SC 2.5.5 Target Size (Enhanced) (AAA)](https://www.w3.org/TR/WCAG22/#target-size-enhanced)**

At 1280 × 768 with a fine pointer, Chromium measured **Sign in** at 416 × 34, **Search** at 199 × 32 and **Create and show key** at 166 × 34 CSS px. These standalone actions exceed the [SC 2.5.8 Target Size (Minimum) (AA)](https://www.w3.org/TR/WCAG22/#target-size-minimum) dimensions but lack a 44 × 44 equivalent on the same page.

Apply the existing touch height to these actions on desktop as well. Verify a 44 × 44 hit area with keyboard, mouse and touch configurations and check that expanded targets do not overlap.

[LoginPage.svelte:141–143](../../console/src/lib/features/identity/login/LoginPage.svelte#L141-L143) ·
[Sidebar.svelte:120–124](../../console/src/lib/shell/Sidebar.svelte#L120-L124) ·
[Sidebar.svelte:216–223](../../console/src/lib/shell/Sidebar.svelte#L216-L223) ·
[ApiKeyPolicyForm.svelte:353–365](../../console/src/lib/features/access/api-keys/ApiKeyPolicyForm.svelte#L353-L365) ·
[controls.css:40–52](../../console/src/styles/controls.css#L40-L52) ·
[controls.css:517–525](../../console/src/styles/controls.css#L517-L525) ·
[tokens.css:65–70](../../console/src/styles/tokens.css#L65-L70)

### S15 · The search shortcut misses enhanced text contrast

**[SC 1.4.6 Contrast (Enhanced) (AAA)](https://www.w3.org/TR/WCAG22/#contrast-enhanced)**

The sidebar shortcut beside **Search** is 12 px regular text. In light mode `#636363` on `#ffffff` yields 6.01:1. In dark mode `#949494` on `#171717` yields 5.91:1. Both meet [SC 1.4.3 Contrast (Minimum) (AA)](https://www.w3.org/TR/WCAG22/#contrast-minimum) but fall short of the 7:1 enhanced threshold.

Use the foreground token for the key hint. Check the computed colors of the shortcut on the idle and hovered button in each theme and verify at least 7:1 before rounding.

[Sidebar.svelte:120–124](../../console/src/lib/shell/Sidebar.svelte#L120-L124) ·
[Sidebar.svelte:226–234](../../console/src/lib/shell/Sidebar.svelte#L226-L234) ·
[tokens.css:8–18](../../console/src/styles/tokens.css#L8-L18) ·
[controls.css:74–79](../../console/src/styles/controls.css#L74-L79)
