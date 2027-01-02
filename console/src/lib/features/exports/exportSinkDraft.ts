import { validated, type Validation } from '#lib/editing/validation.js';
import type { CreateExportSinkInput, ExportSink, UpdateExportSinkInput } from './api';
import type { SinkOutcome } from './presentation';
import {
  compilePresetCredential,
  detectPreset,
  emptyPresetFields,
  findPreset,
  type ExportSinkPresetId
} from './presets';
import {
  editSinkDelivery,
  newSinkDelivery,
  parseSinkCredential,
  parseSinkSettings,
  type SinkDelivery
} from './sinkSettings';

export type ExportSinkDraft = {
  preset: ExportSinkPresetId;
  presetRegion: string;
  presetFields: Record<string, string>;
  name: string;
  destination: string;
  project: string;
  filterProject: string;
  filterRoute: string;
  filterOutcome: '' | SinkOutcome;
  credential: string;
  clearCredential: boolean;
  stripeKey: string;
  delivery: SinkDelivery;
};

export type ExportSinkField = 'name' | 'project' | 'destination' | 'streams' | 'credential';

type ExportSinkRequests = { create: CreateExportSinkInput; update: UpdateExportSinkInput };

export function exportSinkDraft(sink: ExportSink | null): ExportSinkDraft {
  const filter = sink?.filter ?? {};
  const detected = sink ? detectPreset(sink) : { preset: 'custom' as const, region: '' };
  const preset = findPreset(detected.preset);
  return {
    preset: detected.preset,
    presetRegion: detected.region,
    presetFields: emptyPresetFields(preset),
    name: sink?.name ?? '',
    destination: sink?.destination ?? '',
    project: sink?.project_id ?? '',
    filterProject: filter.project ?? '',
    filterRoute: filter.route ?? '',
    filterOutcome: filter.outcome ?? '',
    credential: '',
    clearCredential: false,
    stripeKey: '',
    delivery: sink ? editSinkDelivery(sink) : newSinkDelivery('https')
  };
}

function filterValue(draft: ExportSinkDraft): CreateExportSinkInput['filter'] {
  const filter: NonNullable<CreateExportSinkInput['filter']> = {
    ...(draft.filterProject ? { project: draft.filterProject } : {}),
    ...(draft.filterRoute.trim() ? { route: draft.filterRoute.trim() } : {}),
    ...(draft.filterOutcome && draft.delivery.format !== 'csv_gzip' ? { outcome: draft.filterOutcome } : {})
  };
  return Object.keys(filter).length ? filter : null;
}

export function validateExportSink(
  draft: ExportSinkDraft,
  current: ExportSink | null,
  projectRequired: boolean
): Validation<ExportSinkRequests, ExportSinkField> {
  const name = draft.name.trim();
  const destination = draft.destination.trim();
  const fieldErrors = {
    name: name ? undefined : 'Enter a name.',
    project: projectRequired && !draft.project ? 'Choose a project.' : undefined,
    destination: destination ? undefined : 'Enter a destination.',
    streams: !current && !draft.delivery.streams.length ? 'Choose at least one stream.' : undefined
  };
  const settings = parseSinkSettings(draft.delivery, { editing: Boolean(current), stripeKey: draft.stripeKey });
  if (settings.kind === 'invalid') return { ok: false, fieldErrors, formError: settings.message };
  const credential =
    draft.preset !== 'custom' && draft.delivery.type !== 'stripe_meter'
      ? compilePresetCredential({ preset: draft.preset, clear: draft.clearCredential, fields: draft.presetFields })
      : parseSinkCredential({
          clear: draft.clearCredential,
          type: draft.delivery.type,
          stripeKey: draft.stripeKey,
          json: draft.credential
        });
  if (credential.kind === 'invalid')
    return { ok: false, fieldErrors: { ...fieldErrors, credential: credential.message } };
  return validated<ExportSinkRequests, ExportSinkField>(fieldErrors, () => {
    const { change } = credential;
    const credentialFields =
      change.kind === 'keep' ? {} : { credential: change.kind === 'clear' ? null : change.value };
    // The server will not carry stored parts to a new destination, so there the typed parts are the whole credential.
    const updatedCredential =
      change.kind === 'patch' && destination === current?.destination
        ? { credential_patch: change.value }
        : credentialFields;
    const filter = filterValue(draft);
    return {
      update: {
        name,
        destination,
        filter,
        // An omitted `settings` keeps the stored one, so an emptied field is sent as null.
        settings: settings.settings,
        ...updatedCredential
      },
      create: {
        name,
        type: draft.delivery.type,
        destination,
        project_id: draft.project || null,
        streams: draft.delivery.streams,
        format: draft.delivery.format,
        filter,
        settings: settings.settings,
        ...credentialFields
      }
    };
  });
}
