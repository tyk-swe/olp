import type { Validation } from '#lib/editing/validation.js';
import type { StageInput } from './api.js';

export type StageSource = (
  { kind: 'community'; source: string; name: string } | { kind: 'source'; source: string } | { kind: 'upload' }
) & { pi?: boolean };
export type StageField = 'source' | 'file' | 'pi';
export const stageFields = { source: 'source', archive: 'file', filename: 'file', include_pi: 'pi' } as const;

export function validateSource(input: string, include_pi: boolean): Validation<StageInput, StageField> {
  const text = input.trim();
  const source = text.includes(':') ? text : `npm:${text}`;
  const pkg = /^(?:npm:|community:)(?:@[\w.-]+\/)?[\w.-]+(?:@[\w.*+~^-]+)?$/;
  const git = /^(?:git\+)?https:\/\/[\w.-]+(?::\d+)?\/[\w./-]+#[\w./+-]+(?::[\w./-]+)?$/;
  if (source.length > 500 || (!pkg.test(source) && !git.test(source)))
    return {
      ok: false,
      fieldErrors: { source: 'Enter an npm package or an HTTPS Git URL with a commit, branch or tag.' }
    };
  return { ok: true, value: { source, include_pi } };
}

export function validateUpload(file: File | undefined, maxBytes: number): Validation<File, 'file'> {
  if (!file?.size || !/^.+\.(js|mjs|ts|tgz)$/.test(file.name))
    return { ok: false, fieldErrors: { file: 'Choose a nonempty .js, .mjs, .ts or .tgz file.' } };
  if (file.size > maxBytes) return { ok: false, fieldErrors: { file: 'This file exceeds the runtime upload limit.' } };
  return { ok: true, value: file };
}

export function readArchive(file: File): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(String(reader.result).split(',')[1]);
    reader.onerror = () => reject(reader.error);
    reader.readAsDataURL(file);
  });
}
