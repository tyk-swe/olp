import { describe, expect, it, vi } from 'vitest';
import {
  addBookmark,
  installationOrigin,
  readInstallations,
  removeBookmark,
  saveInstallations,
  storedBookmarks
} from './installations';

const gateway = { name: 'Gateway', origin: 'https://gateway.example.test' };
const other = { name: 'Other', origin: 'https://other.example.test' };
const saved = (entries: unknown) => ({ getItem: () => JSON.stringify(entries) });
const writer = () => {
  const setItem = vi.fn<(key: string, value: string) => void>();
  return { setItem, storage: () => ({ setItem }) };
};

describe('installation bookmarks', () => {
  it.each([
    ['https://Gateway.Example.test:443/', 'https://gateway.example.test'],
    ['https://gateway.example.test:8443', 'https://gateway.example.test:8443'],
    ['http://gateway.example.test', 'http://gateway.example.test'],
    [' https://gateway.example.test/path?query=value#fragment ', 'https://gateway.example.test'],
    ['http://localhost:8080', 'http://localhost:8080'],
    ['http://127.0.0.1:8080', 'http://127.0.0.1:8080'],
    ['http://[::1]:8080', 'http://[::1]:8080']
  ])('accepts and normalizes the installation origin %s', (value, expected) => {
    expect(installationOrigin(value)).toEqual({ ok: true, value: expected });
  });

  it.each([
    'https://user:password@gateway.example.test',
    'file:///tmp/installation',
    'javascript:alert(1)',
    'not a URL'
  ])('rejects an unsafe installation origin %s', (value) => {
    expect(installationOrigin(value).ok).toBe(false);
  });

  it('keeps different localhost ports as distinct installations', () => {
    const { storage } = writer();
    const first = { name: 'First', origin: 'http://localhost:8080' };
    expect(addBookmark(storage, [first], 'Second', 'http://localhost:8081')).toEqual({
      ok: true,
      value: [first, { name: 'Second', origin: 'http://localhost:8081' }]
    });
  });

  it.each([
    () => '{broken',
    () => '{"name":"not a list"}',
    () => {
      throw new Error('storage unavailable');
    }
  ])('ignores unreadable or malformed saved bookmarks', (getItem) => {
    expect(readInstallations({ getItem })).toEqual([]);
  });

  it('bounds the number of saved bookmarks it reads', () => {
    const entries = Array.from({ length: 25 }, (_, index) => ({
      name: `Gateway ${index}`,
      origin: `https://gateway-${index}.example.test`
    }));
    const restored = readInstallations(saved(entries));

    expect(restored.length).toBeLessThan(entries.length);
    expect(restored).toEqual(entries.slice(0, restored.length));
  });

  it('saves bookmarks so the same values can be restored', () => {
    const { setItem } = writer();
    saveInstallations({ setItem }, [gateway]);
    const [key, value] = setItem.mock.lastCall ?? ['', ''];

    expect(setItem).toHaveBeenCalledOnce();
    expect(readInstallations({ getItem: (requested) => (requested === key ? value : null) })).toEqual([gateway]);
  });
});

describe('installation bookmark helpers', () => {
  it('reports a storage failure as a result instead of throwing', () => {
    const result = storedBookmarks(() => {
      throw new Error('storage blocked');
    });

    expect(result.ok).toBe(false);
  });

  it('rejects an invalid bookmark without touching storage', () => {
    const { setItem, storage } = writer();
    const result = addBookmark(storage, [], '   ', 'https://new.example.test');

    expect(result.ok).toBe(false);
    expect(setItem).not.toHaveBeenCalled();
  });

  it('removes and persists a bookmark', () => {
    const { setItem, storage } = writer();
    const result = removeBookmark(storage, [gateway, other], gateway.origin);

    expect(result).toEqual({ ok: true, value: [other] });
    expect(setItem).toHaveBeenCalledOnce();
  });
});
