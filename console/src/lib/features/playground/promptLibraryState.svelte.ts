import { createQuery } from '@tanstack/svelte-query';
import { publicationQueries } from '#lib/domain/publications/api.js';
import {
  getPublication,
  getRevision,
  type Publication,
  type PublicationLabel,
  type Revision
} from '#lib/features/agents/publications/publicationApi.js';
import { errorMessage } from '#lib/management/http.js';
import { useRole } from '#lib/session/useRole.svelte.js';
import type { PlaygroundMessage } from './api';
import {
  buildRenderValues,
  collectPromptVariables,
  findMissingRequiredVariables,
  promptDefinitionToPlayground,
  renderPromptMessages,
  renderPromptTemplate,
  type PlaygroundPromptFields,
  type PromptVariableDescriptor,
  type PromptVariableSchema
} from './promptTemplate';

export type PromptLibraryHost = {
  readTexts: () => string[];
  applyLoadedFields: (fields: PlaygroundPromptFields) => void;
};

export type PublishedPromptInfo = { id: string; name: string; revisionId: string; labels: PublicationLabel[] };

export class PromptLibraryState {
  private readonly access = useRole();
  private loadEpoch = 0;

  selectedPromptId = $state('');
  loadedPublication = $state<Publication | null>(null);
  loadedRevision = $state<Revision | null>(null);
  assignedLabels = $state<PublicationLabel[]>([]);
  variableValues = $state<Record<string, string>>({});
  missingVariables = $state<string[]>([]);
  loading = $state(false);
  loadError = $state('');
  saveOpen = $state(false);

  canRead = $derived(this.access.allows('GET /api/v1/prompts'));
  canCreate = $derived(this.access.allows('POST /api/v1/prompts'));
  canUpdate = $derived(this.access.allows('PUT /api/v1/prompts/{publication_id}'));
  canPublish = $derived(this.access.allows('POST /api/v1/prompts/{publication_id}/publish'));
  canLabel = $derived(this.access.allows('PUT /api/v1/prompts/{publication_id}/labels/{label}'));
  canManage = $derived(this.canCreate || this.canUpdate);

  prompts = createQuery(() => ({ ...publicationQueries.list('prompts'), enabled: this.canRead }));

  activeSchema = $derived<PromptVariableSchema | null>(
    this.loadedRevision?.definition.prompt?.variable_schema ??
      this.loadedPublication?.draft.prompt?.variable_schema ??
      null
  );

  variables = $derived.by<PromptVariableDescriptor[]>(() =>
    collectPromptVariables(this.activeSchema, this.host.readTexts())
  );

  hasVariables = $derived(this.variables.length > 0);

  publishedPrompt = $derived.by<PublishedPromptInfo | null>(() => {
    const pub = this.loadedPublication;
    if (!pub) return null;
    const revisionId = this.loadedRevision?.id ?? pub.revision_id;
    if (!revisionId) return null;
    const labels: PublicationLabel[] = [];
    for (const label of this.loadedRevision?.labels ?? []) {
      if (!labels.includes(label)) labels.push(label);
    }
    for (const label of this.assignedLabels) {
      if (!labels.includes(label)) labels.push(label);
    }
    return { id: pub.id, name: pub.name, revisionId, labels };
  });

  constructor(
    private readonly host: PromptLibraryHost,
    private readonly capturePrincipal: () => () => boolean
  ) {}

  setVariableValue = (name: string, value: string) => {
    this.variableValues = { ...this.variableValues, [name]: value };
    if (value.trim() !== '' && this.missingVariables.includes(name)) {
      this.missingVariables = this.missingVariables.filter((item) => item !== name);
    }
  };

  validateVariables = (): string | null => {
    const missing = findMissingRequiredVariables(this.variables, this.variableValues);
    this.missingVariables = missing;
    if (missing.length === 0) return null;
    return missing.length === 1
      ? `Fill required variable "${missing[0]}" before running.`
      : `Fill required variables before running: ${missing.join(', ')}.`;
  };

  private resolveRenderValues(): Record<string, string> {
    return buildRenderValues(this.variables, this.variableValues);
  }

  renderText = (text: string): string => {
    if (!this.hasVariables) return text;
    return renderPromptTemplate(text, this.resolveRenderValues());
  };

  renderMessages = (messages: readonly PlaygroundMessage[]): PlaygroundMessage[] => {
    if (!this.hasVariables) return [...messages];
    return renderPromptMessages(messages, this.resolveRenderValues());
  };

  exportVariableValues = (): Record<string, string> => {
    const values: Record<string, string> = {};
    for (const variable of this.variables) {
      const value = this.variableValues[variable.name];
      if (value !== undefined && value !== '') {
        values[variable.name] = value;
      }
    }
    return values;
  };

  loadPrompt = async (id: string, revisionId?: string): Promise<boolean> => {
    const trimmedId = id.trim();
    const trimmedRevision = revisionId?.trim() || '';
    if (!trimmedId) {
      this.clearPrompt();
      return false;
    }

    const epoch = ++this.loadEpoch;
    const isCurrent = this.capturePrincipal();
    const samePublication = this.loadedPublication?.id === trimmedId;
    this.selectedPromptId = trimmedId;
    this.loading = true;
    this.loadError = '';

    try {
      const publication = await getPublication('prompts', trimmedId);
      const revision = trimmedRevision ? await getRevision('prompts', trimmedId, trimmedRevision) : null;
      if (!isCurrent() || epoch !== this.loadEpoch) return false;

      const definition = revision?.definition.prompt ?? publication.draft.prompt;
      if (!definition) {
        this.loadError = 'The selected publication does not contain a prompt definition.';
        return false;
      }

      this.loadedPublication = publication;
      this.loadedRevision = revision;
      this.assignedLabels = revision?.labels ? [...revision.labels] : [];
      this.missingVariables = [];

      const mapped = promptDefinitionToPlayground(definition);
      this.host.applyLoadedFields(mapped);

      const nextVars: Record<string, string> = {};
      const descriptors = collectPromptVariables(definition.variable_schema, [
        mapped.systemPrompt,
        mapped.input,
        ...mapped.messages.map((message) => message.content)
      ]);
      for (const descriptor of descriptors) {
        nextVars[descriptor.name] = samePublication ? (this.variableValues[descriptor.name] ?? '') : '';
      }
      this.variableValues = nextVars;
      return true;
    } catch (cause) {
      if (!isCurrent() || epoch !== this.loadEpoch) return false;
      this.loadError = errorMessage(cause, 'Could not load the selected prompt.');
      return false;
    } finally {
      if (isCurrent() && epoch === this.loadEpoch) {
        this.loading = false;
        // A failed load leaves the previous prompt loaded, so the picker follows it.
        this.selectedPromptId = this.loadedPublication?.id ?? '';
      }
    }
  };

  reloadLatestMetadata = async (): Promise<Publication | null> => {
    const id = this.loadedPublication?.id;
    if (!id) return null;
    const epoch = ++this.loadEpoch;
    const isCurrent = this.capturePrincipal();
    this.loading = true;
    this.loadError = '';
    try {
      const latest = await getPublication('prompts', id);
      if (!isCurrent() || epoch !== this.loadEpoch) return null;
      this.loadedPublication = latest;
      this.loadedRevision = null;
      return latest;
    } catch (cause) {
      if (!isCurrent() || epoch !== this.loadEpoch) return null;
      this.loadError = errorMessage(cause, 'Could not reload the latest prompt draft.');
      return null;
    } finally {
      if (isCurrent() && epoch === this.loadEpoch) {
        this.loading = false;
      }
    }
  };

  syncSavedPublication = (publication: Publication, assignedLabel?: PublicationLabel) => {
    this.loadedPublication = publication;
    this.loadedRevision = null;
    this.selectedPromptId = publication.id;
    this.loadError = '';
    if (assignedLabel && !this.assignedLabels.includes(assignedLabel)) {
      this.assignedLabels = [...this.assignedLabels, assignedLabel];
    }
  };

  clearPrompt = () => {
    this.loadEpoch += 1;
    this.selectedPromptId = '';
    this.loadedPublication = null;
    this.loadedRevision = null;
    this.assignedLabels = [];
    this.missingVariables = [];
    this.loading = false;
    this.loadError = '';
  };

  resetForPrincipalChange = () => {
    this.loadEpoch += 1;
    this.selectedPromptId = '';
    this.loadedPublication = null;
    this.loadedRevision = null;
    this.assignedLabels = [];
    this.variableValues = {};
    this.missingVariables = [];
    this.loading = false;
    this.loadError = '';
    this.saveOpen = false;
  };
}
