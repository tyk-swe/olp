<script lang="ts">
  import { tick } from 'svelte';
  import { SvelteMap } from 'svelte/reactivity';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import type { EntityOption, EntitySource } from './entityOptions.js';
  import InlineQueryError from './InlineQueryError.svelte';

  let {
    id,
    source,
    value = $bindable(''),
    values = $bindable(),
    multiple = false,
    reorderable = false,
    delimiter = ',',
    emptyLabel,
    placeholder,
    name,
    disabled = false,
    readonly = false,
    required = false,
    allowCustom = false,
    maxlength,
    manualLabel,
    manualPlaceholder: customManualPlaceholder,
    onchange,
    onvalueschange,
    'aria-invalid': invalid,
    'aria-describedby': describedBy
  }: {
    id: string;
    source: EntitySource;
    value?: string;
    values?: string[];
    multiple?: boolean;
    reorderable?: boolean;
    delimiter?: string;
    emptyLabel: string;
    placeholder?: string;
    name?: string;
    disabled?: boolean;
    readonly?: boolean;
    required?: boolean;
    allowCustom?: boolean;
    maxlength?: number;
    manualLabel?: string;
    manualPlaceholder?: string;
    onchange?: (value: string) => void;
    onvalueschange?: (values: string[]) => void;
    'aria-invalid'?: 'true';
    'aria-describedby'?: string;
  } = $props();

  let activated = $state(false);
  let open = $state(false);
  let manual = $state(false);
  let search = $state('');
  let debouncedSearch = $state('');
  let activeIndex = $state(-1);
  let container: HTMLDivElement | undefined = $state();
  let inputEl: HTMLInputElement | undefined = $state();
  let manualEl: HTMLInputElement | HTMLTextAreaElement | undefined = $state();
  let suppressFocusOpen = false;
  const knownOptions = new SvelteMap<string, EntityOption>();

  // svelte-ignore state_referenced_locally (an entity picker never changes source after mount)
  const options = source({ enabled: () => activated, search: () => debouncedSearch });

  $effect(() => {
    const trimmed = search.trim();
    if (!trimmed) {
      debouncedSearch = '';
      return;
    }
    const timer = setTimeout(() => {
      debouncedSearch = trimmed;
    }, 200);
    return () => clearTimeout(timer);
  });

  const listboxId = $derived(`${id}-listbox`);
  const errorId = $derived(`${id}-picker-error`);

  function parseDelimited(raw: string): string[] {
    const result: string[] = [];
    for (const part of raw.split(/[\r\n,]+/)) {
      const trimmed = part.trim();
      if (trimmed && !result.includes(trimmed)) {
        result.push(trimmed);
      }
    }
    return result;
  }

  function formatDelimited(items: string[]): string {
    return items.join(delimiter === '\n' || delimiter === 'newline' ? '\n' : ', ');
  }

  const allOptions = $derived<EntityOption[]>(options.data ?? []);
  const optionMap = $derived.by(() => {
    const map = new SvelteMap(knownOptions);
    for (const option of allOptions) {
      map.set(option.value, option);
    }
    return map;
  });

  const permissionFallback = $derived(
    options.isAllowed !== undefined ? !options.isAllowed && !options.data : !options.isEnabled && !options.data
  );
  const errorFallback = $derived(options.isError);
  const showManual = $derived(manual || permissionFallback || errorFallback);

  const isLoading = $derived(
    activated &&
      (options.isAllowed ?? true) &&
      (!options.isEnabled || options.isPending || (Boolean(options.isFetching) && allOptions.length === 0))
  );
  const isSearching = $derived(
    activated &&
      options.isEnabled &&
      Boolean(options.serverFiltered) &&
      (search.trim() !== debouncedSearch || Boolean(options.isFetching))
  );

  const selectedValues = $derived<string[]>(
    multiple ? (values !== undefined ? values : parseDelimited(value)) : value ? [value] : []
  );

  const selectedOption = $derived(!multiple && value ? optionMap.get(value) : undefined);

  const filteredOptions = $derived.by(() => {
    const query = search.trim().toLowerCase();
    if (!query) return allOptions;
    if (options.serverFiltered && search.trim() === debouncedSearch) {
      return allOptions;
    }
    return allOptions.filter(
      (option) =>
        option.label.toLowerCase().includes(query) ||
        (option.detail?.toLowerCase().includes(query) ?? false) ||
        option.value.toLowerCase().includes(query)
    );
  });

  const showLoadingState = $derived(isLoading || (isSearching && filteredOptions.length === 0));
  const showListbox = $derived(open && !showLoadingState && filteredOptions.length > 0);
  const statusMessage = $derived.by(() => {
    if (!open) return '';
    if (showLoadingState) return 'Loading options…';
    if (isSearching) return '';
    if (filteredOptions.length === 0) return 'No matching options';
    return `${filteredOptions.length} ${filteredOptions.length === 1 ? 'option' : 'options'}`;
  });

  $effect(() => {
    if (!open) return;
    if (filteredOptions.length === 0) {
      activeIndex = -1;
    } else if (activeIndex < 0 || activeIndex >= filteredOptions.length) {
      const currentIdx = !multiple && value ? filteredOptions.findIndex((o) => o.value === value) : -1;
      activeIndex = currentIdx >= 0 ? currentIdx : 0;
    }
  });

  const displayValue = $derived.by(() => {
    if (multiple) return search;
    if (open) return search;
    return selectedOption ? selectedOption.label : value;
  });

  const effectivePlaceholder = $derived(isLoading ? 'Loading…' : (placeholder ?? emptyLabel));
  const manualPlaceholder = $derived(
    customManualPlaceholder ??
      (multiple ? (delimiter === '\n' ? 'Paste one ID per line' : 'Paste IDs separated by commas') : 'Paste an ID')
  );

  const combinedDescribedBy = $derived(
    [describedBy, errorFallback ? errorId : undefined].filter(Boolean).join(' ') || undefined
  );

  const optionId = (index: number) => `${id}-opt-${index}`;

  function emitMultiple(next: string[]) {
    const unique = [...new Set(next.map((item) => item.trim()).filter(Boolean))];
    if (values !== undefined) {
      values = unique;
      onvalueschange?.(unique);
    } else {
      const formatted = formatDelimited(unique);
      value = formatted;
      onchange?.(formatted);
      onvalueschange?.(unique);
    }
  }

  function rememberOption(optionValue: string) {
    const found = optionMap.get(optionValue);
    if (!found || knownOptions.get(optionValue) === found) return;
    knownOptions.set(optionValue, found);
  }

  function selectSingle(nextValue: string) {
    if (nextValue) rememberOption(nextValue);
    value = nextValue;
    search = '';
    debouncedSearch = '';
    open = false;
    activeIndex = -1;
    onchange?.(nextValue);
  }

  function commitMultiple(optionValue: string) {
    const trimmed = optionValue.trim();
    if (!trimmed) return;
    if (!selectedValues.includes(trimmed)) {
      rememberOption(trimmed);
      emitMultiple([...selectedValues, trimmed]);
    }
  }

  function toggleMulti(optionValue: string) {
    if (selectedValues.includes(optionValue)) {
      emitMultiple(selectedValues.filter((item) => item !== optionValue));
    } else {
      rememberOption(optionValue);
      emitMultiple([...selectedValues, optionValue]);
    }
    search = '';
    debouncedSearch = '';
    activeIndex = filteredOptions.length > 0 ? 0 : -1;
    inputEl?.focus();
  }

  function removeChip(optionValue: string, index: number, origin?: Element | null) {
    if (disabled || readonly) return;
    emitMultiple(selectedValues.filter((item) => item !== optionValue));
    void focusAfterRemoval({
      index,
      origin,
      container: () => container,
      getItems: () => container?.querySelectorAll<HTMLButtonElement>('.chip-remove'),
      fallback: () => inputEl
    });
  }

  async function moveChip(index: number, delta: -1 | 1) {
    if (disabled || readonly) return;
    const target = index + delta;
    if (target < 0 || target >= selectedValues.length) return;
    const next = [...selectedValues];
    const [moved] = next.splice(index, 1);
    next.splice(target, 0, moved);
    emitMultiple(next);
    await tick();
    const movedChip = container?.querySelectorAll<HTMLElement>('.chip')[target];
    if (!movedChip) return;
    const preferredSelector = delta === -1 ? '.chip-move-left' : '.chip-move-right';
    const fallbackSelector = delta === -1 ? '.chip-move-right' : '.chip-move-left';
    const preferred = movedChip.querySelector<HTMLButtonElement>(preferredSelector);
    if (preferred && !preferred.disabled) {
      preferred.focus();
    } else {
      movedChip.querySelector<HTMLButtonElement>(fallbackSelector)?.focus();
    }
  }

  function openDropdown() {
    if (disabled || readonly || showManual) return;
    activated = true;
    if (!open) {
      open = true;
      search = '';
      debouncedSearch = '';
      const currentIdx = !multiple && value ? filteredOptions.findIndex((o) => o.value === value) : -1;
      activeIndex = currentIdx >= 0 ? currentIdx : filteredOptions.length > 0 ? 0 : -1;
    }
  }

  function closeDropdown() {
    open = false;
    search = '';
    debouncedSearch = '';
    activeIndex = -1;
  }

  function focusInputWithoutOpening() {
    if (!inputEl) return;
    suppressFocusOpen = true;
    inputEl.focus();
    suppressFocusOpen = false;
  }

  async function enterManualMode() {
    manual = true;
    closeDropdown();
    await tick();
    manualEl?.focus();
  }

  async function exitManualMode() {
    manual = false;
    open = false;
    await tick();
    focusInputWithoutOpening();
  }

  function scrollActiveOptionIntoView() {
    if (activeIndex < 0) return;
    const optionEl = document.getElementById(optionId(activeIndex));
    if (optionEl) {
      optionEl.scrollIntoView?.({ block: 'nearest' });
      return;
    }
    void tick().then(() => {
      if (open && activeIndex >= 0) {
        document.getElementById(optionId(activeIndex))?.scrollIntoView?.({ block: 'nearest' });
      }
    });
  }

  function handleFocus() {
    if (suppressFocusOpen) return;
    if (!disabled && !readonly && !showManual) {
      openDropdown();
    }
  }

  function handleContainerKeyDown(event: KeyboardEvent) {
    if (event.key === 'Escape' && open) {
      event.preventDefault();
      closeDropdown();
      focusInputWithoutOpening();
    }
  }

  function handleFocusOut(event: FocusEvent) {
    const related = event.relatedTarget as Node | null;
    if (related && container?.contains(related)) return;
    const trimmed = search.trim();
    if (open && trimmed) {
      const query = trimmed.toLowerCase();
      const exact = allOptions.find(
        (option) => option.value.toLowerCase() === query || option.label.toLowerCase() === query
      );
      if (!multiple) {
        if (exact) {
          selectSingle(exact.value);
          return;
        }
        if (allowCustom) {
          selectSingle(trimmed);
          return;
        }
      } else if (allowCustom) {
        commitMultiple(exact ? exact.value : trimmed);
      }
    }
    closeDropdown();
  }

  function handleComboboxInput(event: Event & { currentTarget: HTMLInputElement }) {
    if (readonly) return;
    const next = event.currentTarget.value;
    activated = true;
    search = next;

    if (!multiple) {
      if (next === '') {
        value = '';
        onchange?.('');
      }
      open = true;
      activeIndex = filteredOptions.length > 0 ? 0 : -1;
      if (next !== '' && (allowCustom || filteredOptions.length === 0)) {
        value = next;
        if (!isLoading && !isSearching) {
          onchange?.(next);
        }
      }
    } else {
      open = true;
      activeIndex = filteredOptions.length > 0 ? 0 : -1;
    }
  }

  function handleListboxScroll(event: Event & { currentTarget: HTMLUListElement }) {
    if (!options.hasNextPage || options.isFetchingNextPage || !options.fetchNextPage) return;
    const el = event.currentTarget;
    if (el.scrollTop + el.clientHeight >= el.scrollHeight - 24) {
      void options.fetchNextPage();
    }
  }

  function handleKeyDown(event: KeyboardEvent) {
    if (readonly || disabled) return;
    if (event.key === 'ArrowDown') {
      event.preventDefault();
      if (!open) {
        openDropdown();
      } else if (filteredOptions.length > 0) {
        activeIndex = (activeIndex + 1) % filteredOptions.length;
      }
      scrollActiveOptionIntoView();
    } else if (event.key === 'ArrowUp') {
      event.preventDefault();
      if (!open) {
        openDropdown();
        activeIndex = filteredOptions.length - 1;
      } else if (filteredOptions.length > 0) {
        activeIndex = activeIndex <= 0 ? filteredOptions.length - 1 : activeIndex - 1;
      }
      scrollActiveOptionIntoView();
    } else if (event.key === 'Enter') {
      if (open && activeIndex >= 0 && activeIndex < filteredOptions.length) {
        event.preventDefault();
        const chosen = filteredOptions[activeIndex];
        if (multiple) {
          toggleMulti(chosen.value);
        } else {
          selectSingle(chosen.value);
        }
      } else if (open && multiple && allowCustom && search.trim()) {
        event.preventDefault();
        toggleMulti(search.trim());
      }
    } else if (event.key === 'Backspace' && multiple && search === '' && selectedValues.length > 0) {
      event.preventDefault();
      emitMultiple(selectedValues.slice(0, -1));
    }
  }

  function handleManualInput(event: Event & { currentTarget: HTMLInputElement | HTMLTextAreaElement }) {
    const next = event.currentTarget.value;
    if (multiple && values !== undefined) {
      emitMultiple(parseDelimited(next));
    } else {
      value = next;
      onchange?.(next);
      if (multiple) onvalueschange?.(parseDelimited(next));
    }
  }

  const manualValue = $derived(multiple && values !== undefined ? formatDelimited(values) : value);
</script>

<!-- svelte-ignore a11y_no_static_element_interactions (Focusable controls inside the picker own keyboard interactions; Escape closes the open popover from any nested control.) -->
<div class="entity-picker" bind:this={container} onfocusout={handleFocusOut} onkeydown={handleContainerKeyDown}>
  {#if showManual}
    <div class="manual-control">
      {#if multiple && delimiter === '\n'}
        <textarea
          bind:this={manualEl}
          {id}
          {name}
          class="mono"
          rows="3"
          value={manualValue}
          {disabled}
          {readonly}
          {required}
          aria-invalid={invalid}
          aria-describedby={combinedDescribedBy}
          placeholder={manualPlaceholder}
          autocomplete="off"
          spellcheck="false"
          oninput={handleManualInput}
          onchange={handleManualInput}></textarea>
      {:else}
        <input
          bind:this={manualEl}
          {id}
          {name}
          class="mono"
          {maxlength}
          value={manualValue}
          {disabled}
          {readonly}
          {required}
          aria-invalid={invalid}
          aria-describedby={combinedDescribedBy}
          placeholder={manualPlaceholder}
          autocomplete="off"
          spellcheck="false"
          oninput={handleManualInput}
          onchange={handleManualInput}
        />
      {/if}
      {#if manual && !permissionFallback && !errorFallback && !disabled && !readonly}
        <button
          type="button"
          class="picker-link"
          onclick={() => {
            void exitManualMode();
          }}
        >
          Choose from list
        </button>
      {/if}
    </div>
    {#if errorFallback}
      <div class="picker-error" id={errorId}>
        <InlineQueryError query={options} />
      </div>
    {/if}
  {:else}
    <div class="combobox-shell" class:is-open={open} class:is-multiple={multiple} class:is-disabled={disabled}>
      {#if multiple && selectedValues.length > 0}
        <div class="chip-list" role="list" aria-label="Selected items">
          {#each selectedValues as item, index (item)}
            {@const option = optionMap.get(item)}
            {@const chipText = option ? option.label : item}
            <span class="chip" role="listitem">
              <span class="chip-label" class:mono={!option}>
                {reorderable ? `${index + 1}. ${chipText}` : chipText}
              </span>
              {#if !disabled && !readonly}
                {#if reorderable}
                  <button
                    type="button"
                    class="chip-move chip-move-left"
                    disabled={index === 0}
                    aria-label={`Move ${chipText} left`}
                    onclick={() => {
                      void moveChip(index, -1);
                    }}
                  >
                    <svg class="chip-icon" viewBox="0 0 24 24" aria-hidden="true">
                      <path d="m15 18-6-6 6-6" />
                    </svg>
                  </button>
                  <button
                    type="button"
                    class="chip-move chip-move-right"
                    disabled={index === selectedValues.length - 1}
                    aria-label={`Move ${chipText} right`}
                    onclick={() => {
                      void moveChip(index, 1);
                    }}
                  >
                    <svg class="chip-icon" viewBox="0 0 24 24" aria-hidden="true">
                      <path d="m9 18 6-6-6-6" />
                    </svg>
                  </button>
                {/if}
                <button
                  type="button"
                  class="chip-remove target-hit-area"
                  aria-label={`Remove ${chipText}`}
                  onclick={(event) => removeChip(item, index, event.currentTarget)}
                >
                  ×
                </button>
              {/if}
            </span>
          {/each}
        </div>
      {/if}
      <div class="input-row">
        {#if open}
          <svg class="picker-icon picker-icon-left" viewBox="0 0 24 24" aria-hidden="true">
            <circle cx="11" cy="11" r="7" />
            <path d="m20 20-3.5-3.5" />
          </svg>
        {/if}
        <input
          bind:this={inputEl}
          {id}
          {name}
          type="text"
          role="combobox"
          {maxlength}
          class="combobox-input"
          class:has-left-icon={open}
          class:has-clear={!multiple && !!value && !required && !disabled && !readonly}
          value={displayValue}
          placeholder={multiple && selectedValues.length > 0 ? 'Add another…' : effectivePlaceholder}
          {disabled}
          {readonly}
          required={required && selectedValues.length === 0}
          autocomplete="off"
          spellcheck="false"
          aria-autocomplete="list"
          aria-expanded={open}
          aria-controls={showListbox ? listboxId : undefined}
          aria-activedescendant={showListbox && activeIndex >= 0 && activeIndex < filteredOptions.length
            ? optionId(activeIndex)
            : undefined}
          aria-busy={isLoading || isSearching || undefined}
          aria-invalid={invalid}
          aria-describedby={combinedDescribedBy}
          onfocus={handleFocus}
          onclick={() => {
            if (!open) openDropdown();
          }}
          oninput={handleComboboxInput}
          onkeydown={handleKeyDown}
        />
        {#if !multiple && value && !required && !disabled && !readonly}
          <button
            type="button"
            class="picker-clear"
            aria-label="Clear selection"
            onmousedown={(event) => event.preventDefault()}
            onclick={() => {
              selectSingle('');
              focusInputWithoutOpening();
            }}
          >
            ×
          </button>
        {/if}
        <button
          type="button"
          class="picker-toggle"
          tabindex="-1"
          aria-label={open ? 'Close options' : 'Show options'}
          disabled={disabled || readonly}
          onmousedown={(event) => event.preventDefault()}
          onclick={() => {
            if (open) {
              closeDropdown();
            } else {
              openDropdown();
              inputEl?.focus();
            }
          }}
        >
          <svg class="picker-icon" viewBox="0 0 24 24" aria-hidden="true">
            {#if open}
              <path d="m18 15-6-6-6 6" />
            {:else}
              <path d="m7 15 5 5 5-5" />
              <path d="m7 9 5-5 5 5" />
            {/if}
          </svg>
        </button>
      </div>
    </div>

    <p class="sr-only" role="status" aria-live="polite" aria-atomic="true">{statusMessage}</p>

    {#if open}
      <div class="picker-popover">
        {#if showLoadingState}
          <div class="picker-empty" aria-hidden="true"><Skeleton inline label="Loading options…" /></div>
        {:else if filteredOptions.length === 0}
          <div class="picker-empty">No matching options</div>
        {:else}
          <ul
            id={listboxId}
            class="picker-listbox"
            role="listbox"
            aria-multiselectable={multiple || undefined}
            tabindex="-1"
            aria-label={emptyLabel || 'Options'}
            onscroll={handleListboxScroll}
          >
            {#each filteredOptions as option, index (option.value)}
              {@const selected = selectedValues.includes(option.value)}
              <!-- svelte-ignore a11y_click_events_have_key_events -->
              <li
                id={optionId(index)}
                class="picker-option"
                class:is-active={index === activeIndex}
                class:active-option={index === activeIndex}
                class:is-selected={selected}
                role="option"
                aria-selected={selected}
                onmousedown={(event) => event.preventDefault()}
                onmouseenter={() => {
                  activeIndex = index;
                }}
                onclick={() => {
                  if (multiple) {
                    toggleMulti(option.value);
                  } else {
                    selectSingle(option.value);
                  }
                }}
              >
                <span class="option-text">
                  <span class="option-label">{option.label}</span>{#if option.detail}<span class="option-detail">
                      · {option.detail}
                    </span>{/if}
                </span>
                {#if selected}
                  <svg class="picker-check" viewBox="0 0 24 24" aria-hidden="true">
                    <path d="M20 6 9 17l-5-5" />
                  </svg>
                {/if}
              </li>
            {/each}
          </ul>
          {#if options.hasNextPage && options.fetchNextPage}
            <div class="picker-load-more">
              <button
                type="button"
                class="picker-link"
                disabled={options.isFetchingNextPage}
                onmousedown={(event) => event.preventDefault()}
                onclick={() => options.fetchNextPage?.()}
              >
                {options.isFetchingNextPage ? 'Loading more…' : 'Load more'}
              </button>
            </div>
          {/if}
        {/if}
        <div class="picker-footer">
          <button
            type="button"
            class="picker-link"
            onmousedown={(event) => event.preventDefault()}
            onclick={() => {
              void enterManualMode();
            }}
          >
            {manualLabel ?? 'Paste an ID instead'}
          </button>
        </div>
      </div>
    {/if}
  {/if}
</div>

<style>
  .entity-picker {
    position: relative;
    width: 100%;
    min-width: 0;
  }

  .manual-control {
    display: grid;
    gap: 0.375rem;
  }

  .combobox-shell {
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
    min-width: 0;
  }

  .combobox-shell.is-multiple {
    padding: 0.25rem 0.375rem;
    border: 1px solid var(--border-field);
    border-radius: var(--radius-field);
    background-color: var(--field);
  }

  .combobox-shell.is-multiple:focus-within {
    border-color: var(--focus);
    outline: 2px solid var(--focus);
    outline-offset: -1px;
  }

  .combobox-shell.is-multiple .combobox-input {
    min-height: 1.625rem;
    padding-block: 0.125rem;
    border: 0;
    background: transparent;
    outline: none;
  }

  .combobox-shell.is-multiple .combobox-input:focus-visible {
    outline: none;
  }

  .chip-list {
    display: flex;
    flex-wrap: wrap;
    gap: 0.25rem;
  }

  .chip {
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
    max-width: 100%;
    padding: 0.125rem 0.375rem 0.125rem 0.5rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-pill);
    background: var(--surface-subtle);
    color: var(--foreground);
    font-size: var(--text-caption);
    line-height: 1.4;
  }

  .chip-label {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .chip-move,
  .chip-remove {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 1.125rem;
    height: 1.125rem;
    padding: 0;
    border: 0;
    border-radius: 50%;
    background: transparent;
    color: var(--foreground-muted);
    font-size: 0.875rem;
    line-height: 1;
    cursor: pointer;
  }

  .chip-move:hover:not(:disabled),
  .chip-remove:hover {
    background: var(--surface-hover);
    color: var(--foreground);
  }

  .chip-move:disabled {
    opacity: 0.35;
    cursor: default;
  }

  .chip-icon {
    width: 0.75rem;
    height: 0.75rem;
    fill: none;
    stroke: currentColor;
    stroke-width: 2;
    stroke-linecap: round;
    stroke-linejoin: round;
    pointer-events: none;
  }

  .input-row {
    position: relative;
    display: flex;
    align-items: center;
    width: 100%;
    min-width: 0;
  }

  .combobox-input {
    width: 100%;
    min-width: 0;
    padding-right: 2rem;
  }

  .combobox-input.has-left-icon {
    padding-left: 2rem;
  }

  .combobox-input.has-clear {
    padding-right: 3.25rem;
  }

  .picker-icon {
    width: 1rem;
    height: 1rem;
    fill: none;
    stroke: var(--foreground-muted);
    stroke-width: 2;
    stroke-linecap: round;
    stroke-linejoin: round;
    pointer-events: none;
  }

  .picker-icon-left {
    position: absolute;
    left: 0.625rem;
  }

  .picker-clear,
  .picker-toggle {
    position: absolute;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 1.5rem;
    height: 1.5rem;
    padding: 0;
    border: 0;
    border-radius: var(--radius-item);
    background: transparent;
    color: var(--foreground-muted);
    cursor: pointer;
  }

  .picker-toggle {
    right: 0.375rem;
  }

  .picker-clear {
    right: 1.875rem;
    font-size: 1rem;
    line-height: 1;
  }

  .picker-clear:hover,
  .picker-toggle:hover:not(:disabled) {
    background: var(--surface-hover);
    color: var(--foreground);
  }

  .picker-popover {
    position: absolute;
    z-index: 30;
    top: calc(100% + 4px);
    right: 0;
    left: 0;
    overflow: hidden;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface-raised);
    box-shadow: var(--shadow-popover);
  }

  .picker-listbox {
    max-height: 15rem;
    margin: 0;
    padding: 0.25rem 0;
    overflow-y: auto;
    scroll-padding-block: 0.25rem;
    list-style: none;
  }

  .picker-option {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    padding: 0.4375rem 0.75rem;
    color: var(--foreground);
    font-size: var(--text-control-sm);
    cursor: pointer;
  }

  .picker-option:hover {
    background: var(--surface-hover);
  }

  .option-text {
    min-width: 0;
    overflow-wrap: anywhere;
  }

  .option-label {
    font-weight: 500;
  }

  .option-detail {
    margin-left: 0.25rem;
    color: var(--foreground-muted);
  }

  .picker-check {
    width: 1rem;
    height: 1rem;
    flex: none;
    fill: none;
    stroke: var(--foreground);
    stroke-width: 2;
    stroke-linecap: round;
    stroke-linejoin: round;
  }

  .picker-empty {
    padding: 0.5rem 0.75rem;
    color: var(--foreground-muted);
    font-size: var(--text-control-sm);
  }

  .picker-load-more {
    padding: 0.375rem 0.75rem;
    border-top: 1px solid var(--border-hairline);
  }

  .picker-footer {
    padding: 0.4375rem 0.75rem;
    border-top: 1px solid var(--border-hairline);
    background: var(--surface-subtle);
  }

  .picker-link {
    display: inline-flex;
    align-items: center;
    min-width: var(--target-min);
    min-height: var(--target-min);
    justify-self: start;
    margin-block: -0.1875rem;
    padding: 0;
    border: 0;
    background: transparent;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    font-weight: 500;
    text-decoration: underline;
    text-underline-offset: 2px;
    cursor: pointer;
  }

  .picker-link:hover {
    color: var(--foreground);
  }

  .picker-error {
    margin-top: 0.375rem;
  }

  @media (forced-colors: active) {
    .combobox-shell.is-multiple:focus-within {
      outline: 2px solid Highlight;
      outline-offset: -2px;
    }
  }
</style>
