/** @typedef {Record<string, any>} AstNode */
/** @typedef {{ getText(node: AstNode): string }} SourceCodeLike */
/** @typedef {{ filename?: string; sourceCode: any; report(descriptor: { node: AstNode; messageId: string; data?: Record<string, string> }): void }} RuleContextLike */

const BUSY_IDENTIFIER_RE =
  /(?:^|_|\b)(busy|rowsBusy|pending|isPending|saving|submitting|working|running|loading|inFlight|creating|updating|deleting|revoking|rotating|publishing|retrying|activating|deactivating|removing|importing|exporting|testing|verifying|syncing|refreshing|fetching|isFetching|mutating)(?:$|\b)/i;

const CANCEL_LABEL_RE =
  /^(cancel|close|close editor|back|back to .+|dismiss|keep|no|never mind|done|skip|go back|clear|\{cancelLabel\})$/i;

const RAW_LOADING_TEXT_RE = /^\s*Loading\b[^]*?(?:…|\.\.\.)\s*$/i;

const FORM_INPUT_ELEMENTS = new Set([
  'form',
  'input',
  'textarea',
  'select',
  'InputField',
  'TextareaField',
  'DateTimeField',
  'CheckField',
  'JsonField',
  'KeyValueField',
  'EntityPicker',
  'FormField',
  'FormActions'
]);

/** @param {AstNode} attr */
function getAttrName(attr) {
  if (attr.type === 'SvelteAttribute' || attr.type === 'SvelteShorthandAttribute') {
    return attr.key?.name ?? null;
  }
  return null;
}

/** @param {AstNode} node */
function getElementName(node) {
  if (node.name?.type === 'SvelteName') return node.name.name;
  if (node.name?.type === 'Identifier') return node.name.name;
  return null;
}

/**
 * @param {AstNode} node
 * @param {SourceCodeLike} sourceCode
 */
function isSrOnlyElement(node, sourceCode) {
  const attrs = node.startTag?.attributes ?? [];
  for (const attr of attrs) {
    if (getAttrName(attr) !== 'class') continue;
    const text = sourceCode.getText(attr);
    if (/\bsr-only\b/.test(text)) return true;
  }
  return false;
}

/**
 * @param {AstNode} node
 * @param {SourceCodeLike} sourceCode
 */
function hasRoleStatus(node, sourceCode) {
  const attrs = node.startTag?.attributes ?? [];
  for (const attr of attrs) {
    if (getAttrName(attr) !== 'role') continue;
    const text = sourceCode.getText(attr);
    if (/['"]status['"]/.test(text)) return true;
  }
  return false;
}

/**
 * @param {AstNode} node
 * @param {SourceCodeLike} sourceCode
 */
function isCloseIconOnly(node, sourceCode) {
  const meaningful = (node.children ?? []).filter(
    /** @param {AstNode} child */
    (child) => !(child.type === 'SvelteText' && child.value.trim() === '')
  );
  if (meaningful.length !== 1) return false;
  const only = meaningful[0];
  if (only.type !== 'SvelteElement') return false;
  if (getElementName(only) !== 'NavIcon') return false;
  return /name=['"]close['"]/.test(sourceCode.getText(only));
}

/**
 * @param {AstNode} node
 * @param {SourceCodeLike} sourceCode
 */
function getButtonLabel(node, sourceCode) {
  /** @type {string[]} */
  const parts = [];
  for (const child of node.children ?? []) {
    if (child.type === 'SvelteText') {
      parts.push(child.value);
    } else if (child.type === 'SvelteMustacheTag') {
      parts.push(sourceCode.getText(child));
    }
  }
  return parts.join('').replace(/\s+/g, ' ').trim();
}

/**
 * @param {AstNode} node
 * @param {SourceCodeLike} sourceCode
 */
function hasBusyReference(node, sourceCode) {
  if (!node) return false;
  return BUSY_IDENTIFIER_RE.test(sourceCode.getText(node));
}

/** @type {import('eslint').ESLint.Plugin} */
export const consoleUxPlugin = {
  meta: { name: 'console-ux' },
  rules: {
    'no-bare-empty-state': {
      meta: {
        type: 'problem',
        docs: { description: 'Require explanatory body copy on QueryTable and EmptyState components.' },
        schema: [],
        messages: {
          queryTableMissingEmptyText:
            'QueryTable must pass emptyText so empty states include contextual guidance beyond the title.',
          emptyStateMissingBody:
            'EmptyState must include explanatory body copy (children or children prop) in addition to title.'
        }
      },
      /** @param {RuleContextLike} context */
      create(context) {
        const filename = context.filename ?? '';
        const isQueryTableDef = filename.endsWith('/QueryTable.svelte') || filename.endsWith('\\QueryTable.svelte');
        const isEmptyStateDef = filename.endsWith('/EmptyState.svelte') || filename.endsWith('\\EmptyState.svelte');

        return {
          /** @param {AstNode} node */
          SvelteElement(node) {
            const name = getElementName(node);
            const attrs = node.startTag?.attributes ?? [];
            const attrNames = new Set(attrs.map(getAttrName).filter(Boolean));

            if (name === 'QueryTable' && !isQueryTableDef) {
              if (!attrNames.has('emptyText')) {
                context.report({ node, messageId: 'queryTableMissingEmptyText' });
              }
              return;
            }

            if (name === 'EmptyState' && !isEmptyStateDef && !isQueryTableDef) {
              if (attrNames.has('children')) return;
              const hasBody = (node.children ?? []).some(
                /** @param {AstNode} child */
                (child) => {
                  if (child.type === 'SvelteSnippetBlock') return false;
                  if (child.type === 'SvelteText' && child.value.trim() === '') return false;
                  return true;
                }
              );
              if (!hasBody) {
                context.report({ node, messageId: 'emptyStateMissingBody' });
              }
            }
          }
        };
      }
    },

    'no-raw-loading-text': {
      meta: {
        type: 'problem',
        docs: { description: 'Disallow raw "Loading…" status text outside Skeleton or <option> elements.' },
        schema: [],
        messages: { rawLoadingText: 'Use <Skeleton label="..." /> instead of raw "{{text}}" loading text.' }
      },
      /** @param {RuleContextLike} context */
      create(context) {
        const filename = context.filename ?? '';
        if (filename.endsWith('/Skeleton.svelte') || filename.endsWith('\\Skeleton.svelte')) {
          return {};
        }
        const sourceCode = context.sourceCode;
        const ignoredTags = new Set(['option', 'button', 'Button', 'Skeleton', 'QueryView', 'QueryTable']);

        return {
          /** @param {AstNode} node */
          SvelteElement(node) {
            const name = getElementName(node);
            if (!name || ignoredTags.has(name)) return;
            if (isSrOnlyElement(node, sourceCode)) return;

            const children = (node.children ?? []).filter(
              /** @param {AstNode} child */
              (child) => !(child.type === 'SvelteText' && child.value.trim() === '')
            );
            if (children.length === 1 && children[0].type === 'SvelteText') {
              const value = children[0].value.trim();
              if (RAW_LOADING_TEXT_RE.test(value)) {
                context.report({ node, messageId: 'rawLoadingText', data: { text: value } });
                return;
              }
            }

            if (hasRoleStatus(node, sourceCode)) {
              const directText = (node.children ?? [])
                .filter(
                  /** @param {AstNode} child */
                  (child) => child.type === 'SvelteText'
                )
                .map(
                  /** @param {AstNode} child */
                  (child) => child.value
                )
                .join(' ')
                .trim();
              if (RAW_LOADING_TEXT_RE.test(directText)) {
                context.report({ node, messageId: 'rawLoadingText', data: { text: directText } });
              }
            }
          }
        };
      }
    },

    'require-button-busy': {
      meta: {
        type: 'problem',
        docs: { description: 'Require busy prop on non-cancel Button elements disabled on busy/in-flight state.' },
        schema: [],
        messages: {
          missingBusy:
            'Non-cancel <Button> is disabled on an in-flight/busy flag without passing busy. Pass busy={...} (or busy={activeKey === "..."}) so the spinner animates.'
        }
      },
      /** @param {RuleContextLike} context */
      create(context) {
        const filename = context.filename ?? '';
        if (filename.endsWith('/Button.svelte') || filename.endsWith('\\Button.svelte')) {
          return {};
        }
        const sourceCode = context.sourceCode;

        return {
          /** @param {AstNode} node */
          SvelteElement(node) {
            if (getElementName(node) !== 'Button') return;
            const attrs = node.startTag?.attributes ?? [];
            const attrNames = new Set(attrs.map(getAttrName).filter(Boolean));
            if (attrNames.has('busy') || attrNames.has('aria-busy')) return;

            const disabledAttr = attrs.find(
              /** @param {AstNode} attr */
              (attr) => getAttrName(attr) === 'disabled'
            );
            if (!disabledAttr) return;
            if (!hasBusyReference(disabledAttr, sourceCode)) return;

            if (isCloseIconOnly(node, sourceCode)) return;
            const label = getButtonLabel(node, sourceCode);
            if (CANCEL_LABEL_RE.test(label)) return;

            context.report({ node, messageId: 'missingBusy' });
          }
        };
      }
    },

    'require-form-dialog': {
      meta: {
        type: 'problem',
        docs: {
          description: 'Require FormDialog instead of raw Dialog for dialogs with dirty state, forms, or form inputs.'
        },
        schema: [],
        messages: {
          useFormDialog:
            'Use FormDialog (#lib/components/FormDialog.svelte) instead of raw Dialog for form dialogs so backdrop dismissal is disabled and dirty/busy guards are unified.'
        }
      },
      /** @param {RuleContextLike} context */
      create(context) {
        const filename = context.filename ?? '';
        if (filename.endsWith('/FormDialog.svelte') || filename.endsWith('\\FormDialog.svelte')) {
          return {};
        }

        /** @type {AstNode[]} */
        const dialogStack = [];
        /** @type {Set<AstNode>} */
        const reported = new Set();

        /** @param {AstNode} dialogNode */
        function reportDialog(dialogNode) {
          if (reported.has(dialogNode)) return;
          reported.add(dialogNode);
          context.report({ node: dialogNode, messageId: 'useFormDialog' });
        }

        return {
          /** @param {AstNode} node */
          SvelteElement(node) {
            const name = getElementName(node);
            if (name === 'Dialog') {
              dialogStack.push(node);
              const attrs = node.startTag?.attributes ?? [];
              const attrNames = new Set(attrs.map(getAttrName).filter(Boolean));
              if (attrNames.has('dirty')) {
                reportDialog(node);
              }
              return;
            }

            if (dialogStack.length > 0 && name && FORM_INPUT_ELEMENTS.has(name)) {
              reportDialog(dialogStack[dialogStack.length - 1]);
            }
          },
          /** @param {AstNode} node */
          'SvelteElement:exit'(node) {
            if (getElementName(node) === 'Dialog') {
              dialogStack.pop();
            }
          }
        };
      }
    }
  }
};
