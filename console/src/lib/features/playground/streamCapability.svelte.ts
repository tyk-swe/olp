import { readResult } from '#lib/editing/result.js';
import { simulateRouting } from '#lib/domain/routes/simulation.js';
import type { PlaygroundSurface } from './playgroundPlan';
import { parseRoutingPreferences } from './validation';

const streamVerifyFailed = 'Streaming capability could not be verified; the route may reject the stream.';
const streamCheckDebounceMs = 200;

export type StreamCheckStatus = 'idle' | 'checking' | 'ok' | 'unsupported' | 'unknown';

export type StreamCapabilityContext = {
  route: string;
  hasActiveRoute: boolean;
  surface: PlaygroundSurface;
  routing: string;
};

export class StreamCapabilityCheck {
  enabled = $state(false);
  status = $state<StreamCheckStatus>('idle');
  message = $state('');
  private abort: AbortController | null = null;
  private timer: ReturnType<typeof setTimeout> | undefined;
  private serial = 0;

  constructor(
    private readonly readContext: () => StreamCapabilityContext,
    private readonly capturePrincipal: () => () => boolean
  ) {}

  cancel = () => {
    clearTimeout(this.timer);
    this.timer = undefined;
    this.abort?.abort();
    this.abort = null;
  };

  reset = () => {
    this.cancel();
    this.serial++;
    this.status = 'idle';
    this.message = '';
  };

  disable = () => {
    this.enabled = false;
    this.reset();
  };

  toggle = (enabled: boolean) => {
    this.enabled = enabled;
    if (enabled) void this.check();
    else this.reset();
  };

  schedule = () => {
    if (!this.enabled) return;
    this.cancel();
    this.serial++;
    this.status = 'checking';
    this.message = '';
    this.timer = setTimeout(() => {
      this.timer = undefined;
      void this.check();
    }, streamCheckDebounceMs);
  };

  private setProblem(status: 'unknown' | 'unsupported', message: string) {
    this.status = status;
    this.message = message;
  }

  private async check() {
    this.cancel();
    const serial = ++this.serial;
    this.message = '';
    const { route, hasActiveRoute, surface, routing } = this.readContext();
    if (!hasActiveRoute) {
      this.setProblem('unknown', 'The route slug is not an active route, so streaming support cannot be verified.');
      return;
    }
    const preferences = parseRoutingPreferences(routing || '{}');
    if (!preferences.ok) {
      this.setProblem('unknown', streamVerifyFailed);
      return;
    }
    const isCurrent = this.capturePrincipal();
    const controller = new AbortController();
    this.abort = controller;
    this.status = 'checking';
    const result = await readResult(() =>
      simulateRouting({ route, surface, mode: 'streaming', preferences: preferences.value }, controller.signal)
    );
    if (this.abort === controller) this.abort = null;
    if (!isCurrent() || serial !== this.serial || controller.signal.aborted) return;
    if (!result.ok) {
      this.setProblem('unknown', streamVerifyFailed);
      return;
    }
    if (result.value.some((decision) => decision.attempt != null)) {
      this.status = 'ok';
      return;
    }
    this.setProblem('unsupported', 'No published target reports streaming eligibility for this route and surface.');
  }
}
