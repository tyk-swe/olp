import { describe, expect, it, vi } from 'vitest';
import {
  pageTransition,
  type PageNavigation,
  type ViewEnvironment
} from './pageTransition';

function target(path: string) {
  return {
    url: new URL(path, 'https://console.example.test')
  } as NonNullable<PageNavigation['to']>;
}

function navigation(
  from: string,
  to: string,
  complete = Promise.resolve()
): PageNavigation {
  return { from: target(from), to: target(to), complete };
}

function view(overrides: Partial<ViewEnvironment> = {}) {
  const updates: Promise<void>[] = [];
  const startViewTransition = vi.fn((update: () => Promise<void>) => {
    updates.push(update());
  });
  return {
    updates,
    startViewTransition,
    reducedMotion: () => false,
    ...overrides
  };
}

describe('page transitions', () => {
  it('holds the new page until the transition has captured the old one', async () => {
    const finished = Promise.withResolvers<void>();
    const environment = view();

    await pageTransition(
      navigation('/providers', '/routes', finished.promise),
      environment
    );
    const update = vi.fn();
    void environment.updates[0]?.then(update);
    await Promise.resolve();
    expect(update).not.toHaveBeenCalled();

    finished.resolve();
    await environment.updates[0];
    expect(environment.startViewTransition).toHaveBeenCalledOnce();
  });

  it('settles the transition when the navigation fails', async () => {
    const environment = view();

    await pageTransition(
      navigation('/providers', '/routes', Promise.reject(new Error('aborted'))),
      environment
    );

    await expect(environment.updates[0]).resolves.toBeUndefined();
  });

  it.each([
    ['only the query changes', '/usage?window=1d', '/usage?window=7d', false],
    ['reduced motion is requested', '/providers', '/routes', true]
  ])('navigates immediately when %s', (_, from, to, reduced) => {
    const environment = view({ reducedMotion: () => reduced });

    expect(pageTransition(navigation(from, to), environment)).toBeUndefined();
    expect(environment.startViewTransition).not.toHaveBeenCalled();
  });

  it('navigates immediately when the browser has no view transitions', () => {
    expect(
      pageTransition(
        navigation('/providers', '/routes'),
        view({ startViewTransition: undefined })
      )
    ).toBeUndefined();
  });
});
