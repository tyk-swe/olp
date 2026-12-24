import { mount, unmount } from 'svelte';
import { describe, expect, it, onTestFinished, vi } from 'vitest';
import { requestQueries } from '#lib/domain/requests/api.js';
import { OPERATION_KINDS } from '#lib/management/enums.js';
import { mountState } from '#test/mount.js';
import RequestFilters from './RequestFilters.svelte';
import { requestUrl } from './requestListState.js';

describe('RequestFilters', () => {
  it('renders status presets, keeps status_class and status_code mutually clear, and provides structured operation/error controls', async () => {
    const onApply = vi.fn((event: SubmitEvent) => event.preventDefault());
    const onReset = vi.fn();
    const onStatusClassChange = vi.fn();
    const stateRef = $state(requestUrl.state(new URLSearchParams()));

    const { target, value: component } = mountState(({ target }) => {
      return mount(RequestFilters, {
        target,
        props: {
          listState: stateRef,
          onApply,
          onReset,
          onStatusClassChange
        }
      });
    });
    onTestFinished(() => unmount(component));

    // Operation select contains all OPERATION_KINDS
    const opSelect = target.querySelector<HTMLSelectElement>('select[name="operation"]');
    expect(opSelect).not.toBeNull();
    const opValues = [...(opSelect?.options ?? [])].map((option) => option.value).filter(Boolean);
    expect(opValues).toEqual([...OPERATION_KINDS]);

    // Error class input has datalist suggestions
    const errorInput = target.querySelector<HTMLInputElement>('input[name="error"]');
    expect(errorInput?.getAttribute('list')).toBe('request-error-classes');
    const errorOptions = [...target.querySelectorAll<HTMLOptionElement>('#request-error-classes option')].map(
      (option) => option.value
    );
    expect(errorOptions).toContain('upstream_error');
    expect(errorOptions).toContain('rate_limit_exceeded');

    // Selecting a status preset updates statusClass, clears statusCode, and fires onStatusClassChange
    const errorsRadio = target.querySelector<HTMLInputElement>('input[name="status_class"][value="errors"]');
    expect(errorsRadio).not.toBeNull();
    errorsRadio!.checked = true;
    errorsRadio!.dispatchEvent(new Event('change', { bubbles: true }));
    expect(stateRef.statusClass).toBe('errors');
    expect(stateRef.statusCode).toBe('');
    expect(onStatusClassChange).toHaveBeenCalledTimes(1);

    // Typing an exact status code clears statusClass
    const statusInput = target.querySelector<HTMLInputElement>('input[name="status"]');
    expect(statusInput).not.toBeNull();
    statusInput!.value = '429';
    statusInput!.dispatchEvent(new Event('input', { bubbles: true }));
    expect(stateRef.statusCode).toBe('429');
    expect(stateRef.statusClass).toBe('');

    // Clicking "All" preset clears statusCode even when statusClass was already empty
    const allRadio = target.querySelector<HTMLInputElement>('input[name="status_class"][value=""]');
    expect(allRadio?.checked).toBe(false);
    allRadio!.checked = true;
    allRadio!.dispatchEvent(new Event('change', { bubbles: true }));
    expect(stateRef.statusCode).toBe('');
    expect(stateRef.statusClass).toBe('');
    expect(onStatusClassChange).toHaveBeenCalledTimes(2);

    // Request / Trace ID input classifies UUID vs trace ID
    const idInput = target.querySelector<HTMLInputElement>('input[name="id_lookup"]');
    expect(idInput).not.toBeNull();

    const uuid = '123e4567-e89b-12d3-a456-426614174000';
    idInput!.value = uuid;
    idInput!.dispatchEvent(new Event('input', { bubbles: true }));
    expect(stateRef.requestId).toBe(uuid);
    expect(stateRef.traceId).toBe('');

    const traceId = '0123456789abcdef0123456789abcdef';
    idInput!.value = traceId;
    idInput!.dispatchEvent(new Event('input', { bubbles: true }));
    expect(stateRef.requestId).toBe('');
    expect(stateRef.traceId).toBe(traceId);
  });

  it('pauses polling when a cursor is active and resumes on page one', () => {
    const pageOne = requestQueries.page({ limit: 50 }, undefined, 10_000);
    expect(pageOne.refetchInterval).toBe(10_000);
    expect(pageOne.refetchIntervalInBackground).toBe(false);

    const pageTwo = requestQueries.page({ limit: 50 }, 'cursor-page-2', 10_000);
    expect(pageTwo.refetchInterval).toBe(false);
    expect(pageTwo.refetchIntervalInBackground).toBe(false);

    const disabled = requestQueries.page({ limit: 50 }, undefined, false);
    expect(disabled.refetchInterval).toBe(false);
  });
});
