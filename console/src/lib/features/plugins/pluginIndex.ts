import type { Validation } from '#lib/editing/validation.js';
import { errorMessage, fieldIssues } from '#lib/management/http.js';
import type { PluginIndex, PluginIndexEntry, PluginIndexRelease } from '#lib/domain/plugins/api.js';

export function pluginProblem(error: unknown): string {
  const message = errorMessage(error);
  const field = fieldIssues(error)[0]?.field;
  return field ? `${message} (${field})` : message;
}

export function pluginTitle(plugin: { manifest: { name: string; version: string } }): string {
  return plugin.manifest.version ? `${plugin.manifest.name} ${plugin.manifest.version}` : plugin.manifest.name;
}

export function releaseStatus(release: PluginIndexRelease): string {
  if (release.approved) return 'Approved';
  if (release.installed) return 'Installed, awaiting approval';
  return 'Not installed';
}

export function indexEntryForDigest(
  index: PluginIndex | undefined,
  digest: string
): { plugin: PluginIndexEntry; release: PluginIndexRelease } | null {
  for (const plugin of index?.items ?? []) {
    const release = plugin.releases.find((candidate) => candidate.digest === digest);
    if (release) return { plugin, release };
  }
  return null;
}

export function sourceURL(
  plugin: Pick<PluginIndexEntry, 'repository' | 'path'>,
  release: Pick<PluginIndexRelease, 'commit'>
): string {
  return `${plugin.repository}/tree/${release.commit}/${plugin.path}`;
}

export function validateModule(file: File | undefined): Validation<File, 'module'> {
  return file?.size
    ? { ok: true, value: file }
    : { ok: false, fieldErrors: { module: 'Choose a nonempty WebAssembly module.' } };
}
