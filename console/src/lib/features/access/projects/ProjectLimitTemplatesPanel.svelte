<script lang="ts">
  import Fields from './LimitTemplateFields.svelte';
  import {
    namedLimitsError,
    namedLimitForm,
    namedLimitsInput
  } from '#lib/features/budgets/namedLimits.js';
  import {
    getProjectLimitTemplates,
    putProjectLimitTemplates,
    type ProjectLimitTemplates
  } from './api';
  import { projectKeys } from '#lib/domain/projects/projectKeys.js';
  import ProjectPolicyEditor from './ProjectPolicyEditor.svelte';

  let {
    projectId,
    editable = true
  }: { projectId: string; editable?: boolean } = $props();
</script>

<ProjectPolicyEditor
  name="limit templates"
  savedMessage="Limit templates saved."
  help="Manage shared limit ceilings for this project. Changes apply to every referencing key, end-user policy and budget group."
  queryKey={projectKeys.limitTemplates(projectId)}
  fetch={(signal) => getProjectLimitTemplates(projectId, signal)}
  save={(etag, input) => putProjectLimitTemplates(projectId, etag, input)}
  toForm={(doc?: ProjectLimitTemplates) => namedLimitForm(doc?.templates)}
  toInput={namedLimitsInput}
  validate={(form) => namedLimitsError(form, 'template')}
  fields={Fields}
  prefix={`project-${projectId}-templates`}
  {editable}
/>
