import { confirmAction } from '#lib/components/confirm.js';
import type { PublicationLabel } from './publicationApi.js';

export type ProductionPromotionConfirmation = {
  readonly label: PublicationLabel;
  readonly publicationName: string;
  readonly revisionId: string;
  readonly confirmLabel?: string;
};

/**
 * Gates production label promotions behind a destructive confirmation dialog.
 * Non-production labels (such as staging) resolve immediately without prompting.
 */
export async function confirmProductionPromotion({
  label,
  publicationName,
  revisionId,
  confirmLabel = 'Promote 100%'
}: ProductionPromotionConfirmation): Promise<boolean> {
  if (label !== 'production') return true;
  const shortRevision = revisionId.slice(0, 8);
  return confirmAction({
    title: `Promote ${shortRevision} to 100% production?`,
    body: `All live production traffic for ${publicationName} will shift to ${revisionId}.`,
    confirmLabel,
    danger: true
  });
}
