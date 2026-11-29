import type { OnNavigate } from '$app/navigation';

export type PageNavigation = Pick<OnNavigate, 'from' | 'to' | 'complete'>;

export type ViewEnvironment = {
  readonly startViewTransition:
    ((update: () => Promise<void>) => unknown) | undefined;
  readonly reducedMotion: () => boolean;
};

export function pageTransition(
  navigation: PageNavigation,
  view: ViewEnvironment
): Promise<void> | undefined {
  const from = navigation.from?.url.pathname;
  const to = navigation.to?.url.pathname;
  const start = view.startViewTransition;
  if (!start || !to || from === to || view.reducedMotion()) return;
  return new Promise((resolve) => {
    start(async () => {
      resolve();
      await navigation.complete.catch(() => undefined);
    });
  });
}
