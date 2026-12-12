<script lang="ts">
  import { page } from '$app/state';
  import TaskDetailPage from '#lib/features/agents/activity/TaskDetailPage.svelte';
</script>

{#key page.params.taskId}
  <TaskDetailPage taskID={page.params.taskId ?? ''} />
{/key}
