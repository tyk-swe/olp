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

const GENERIC_ELEMENTS = new Set(['div', 'span']);
const INVALID_GENERIC_ROLES = new Set(['', 'generic', 'presentation', 'none']);
const NUMERIC_ONLY_RE = /^\s*[+-]?\d+(?:[.,]\d+)?%?\s*$/;
const NUMERIC_OR_WS_RE = /^[\s\d.,+%-]*$/;
const REMOVE_ACTION_RE = /\b(?:remove|delete)\b/i;
const LIST_MUTATION_RE = /\.(?:filter|splice)\s*\(/;
const FOCUS_HANDOFF_IMPORT_RE = /(?:^|\/)focusHandoff(?:\.[cm]?[jt]s)?$/;

/** @param {AstNode} attr */
function getAttrName(attr) {
  if (attr.type === 'SvelteAttribute' || attr.type === 'SvelteShorthandAttribute') {
    return attr.key?.name ?? null;
  }
  return null;
}

/** @param {AstNode} attr */
function getStaticStringAttrValue(attr) {
  if (attr.type !== 'SvelteAttribute') return null;
  const parts = attr.value ?? [];
  if (parts.length === 0) return '';
  if (parts.every(/** @param {AstNode} part */ (part) => part.type === 'SvelteLiteral')) {
    return parts.map(/** @param {AstNode} part */ (part) => part.value).join('');
  }
  if (
    parts.length === 1 &&
    parts[0].type === 'SvelteMustacheTag' &&
    parts[0].expression?.type === 'Literal' &&
    typeof parts[0].expression.value === 'string'
  ) {
    return parts[0].expression.value;
  }
  return null;
}

/** @param {AstNode} attr */
function isNonEmptyAttr(attr) {
  if (attr.type === 'SvelteShorthandAttribute') return true;
  if (attr.type !== 'SvelteAttribute') return false;
  const staticValue = getStaticStringAttrValue(attr);
  if (staticValue !== null) return staticValue.trim().length > 0;
  const parts = attr.value ?? [];
  if (
    parts.length === 1 &&
    parts[0].type === 'SvelteMustacheTag' &&
    parts[0].expression?.type === 'Identifier' &&
    parts[0].expression.name === 'undefined'
  ) {
    return false;
  }
  return parts.length > 0;
}

/** @param {AstNode} expr */
function isBareNumericExpression(expr) {
  if (!expr) return false;
  if (expr.type === 'Literal') {
    if (typeof expr.value === 'number') return true;
    if (typeof expr.value === 'string') return NUMERIC_ONLY_RE.test(expr.value);
    return false;
  }
  if (expr.type === 'UnaryExpression' && (expr.operator === '+' || expr.operator === '-')) {
    return isBareNumericExpression(expr.argument);
  }
  if (expr.type === 'TemplateLiteral') {
    const quasis = expr.quasis ?? [];
    const expressions = expr.expressions ?? [];
    if (expressions.length === 0) {
      const text = quasis.map(/** @param {AstNode} q */ (q) => q.value?.cooked ?? q.value?.raw ?? '').join('');
      return NUMERIC_ONLY_RE.test(text);
    }
    return quasis.every(/** @param {AstNode} q */ (q) => NUMERIC_OR_WS_RE.test(q.value?.cooked ?? q.value?.raw ?? ''));
  }
  if (expr.type === 'CallExpression') {
    if (expr.callee?.type === 'Identifier' && (expr.callee.name === 'String' || expr.callee.name === 'Number')) {
      return true;
    }
    if (
      expr.callee?.type === 'MemberExpression' &&
      !expr.callee.computed &&
      expr.callee.property?.type === 'Identifier' &&
      expr.callee.property.name === 'toString'
    ) {
      return true;
    }
  }
  return false;
}

/** @param {AstNode} attr */
function isBareNumericLabelAttr(attr) {
  if (attr.type !== 'SvelteAttribute') return false;
  const parts = attr.value ?? [];
  if (parts.length === 0) return false;
  if (parts.length === 1) {
    const only = parts[0];
    if (only.type === 'SvelteLiteral') return NUMERIC_ONLY_RE.test(only.value);
    if (only.type === 'SvelteMustacheTag') return isBareNumericExpression(only.expression);
    return false;
  }
  return parts.every(
    /** @param {AstNode} part */
    (part) =>
      (part.type === 'SvelteLiteral' && NUMERIC_OR_WS_RE.test(part.value)) ||
      (part.type === 'SvelteMustacheTag' && isBareNumericExpression(part.expression))
  );
}

/** @param {AstNode} node */
function hasBareNumericChildren(node) {
  const meaningful = (node.children ?? []).filter(
    /** @param {AstNode} child */
    (child) => !(child.type === 'SvelteText' && child.value.trim() === '') && child.type !== 'SvelteHTMLComment'
  );
  if (meaningful.length === 0) return false;
  return meaningful.every(
    /** @param {AstNode} child */
    (child) =>
      (child.type === 'SvelteText' && NUMERIC_ONLY_RE.test(child.value)) ||
      (child.type === 'SvelteMustacheTag' && isBareNumericExpression(child.expression))
  );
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

/**
 * @param {AstNode} expr
 * @param {Set<string>} out
 */
function collectCalledIdentifiers(expr, out) {
  if (!expr || typeof expr !== 'object') return;
  if (expr.type === 'Identifier') {
    out.add(expr.name);
    return;
  }
  if (expr.type === 'CallExpression') {
    if (expr.callee?.type === 'Identifier') {
      out.add(expr.callee.name);
    }
    return;
  }
  if (expr.type === 'ArrowFunctionExpression' || expr.type === 'FunctionExpression') {
    if (expr.body?.type === 'BlockStatement') {
      for (const stmt of expr.body.body ?? []) {
        if (stmt.type === 'ExpressionStatement') {
          collectCalledIdentifiers(stmt.expression, out);
        } else if (stmt.type === 'ReturnStatement') {
          collectCalledIdentifiers(stmt.argument, out);
        }
      }
    } else {
      collectCalledIdentifiers(expr.body, out);
    }
    return;
  }
  if (expr.type === 'UnaryExpression' && expr.operator === 'void') {
    collectCalledIdentifiers(expr.argument, out);
    return;
  }
  if (expr.type === 'SequenceExpression') {
    for (const item of expr.expressions ?? []) {
      collectCalledIdentifiers(item, out);
    }
  }
}

/**
 * @param {AstNode} attr
 * @param {SourceCodeLike} sourceCode
 * @param {Map<string, AstNode>} scriptFunctions
 */
function onclickMutatesList(attr, sourceCode, scriptFunctions) {
  const text = sourceCode.getText(attr);
  if (LIST_MUTATION_RE.test(text)) return true;

  const parts = attr.value ?? [];
  /** @type {Set<string>} */
  const called = new Set();
  for (const part of parts) {
    if (part.type === 'SvelteMustacheTag') {
      collectCalledIdentifiers(part.expression, called);
    }
  }
  for (const fnName of called) {
    const fnNode = scriptFunctions.get(fnName);
    if (fnNode && LIST_MUTATION_RE.test(sourceCode.getText(fnNode))) {
      return true;
    }
  }
  return false;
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
    },

    'no-generic-aria-label': {
      meta: {
        type: 'problem',
        docs: {
          description: 'Disallow aria-label or aria-labelledby on generic div/span elements without a valid ARIA role.'
        },
        schema: [],
        messages: {
          genericAriaLabel:
            '<{{element}}> cannot use {{attr}} without a valid ARIA role. Use a semantic landmark element (such as <section>) or add an explicit non-generic role.'
        }
      },
      /** @param {RuleContextLike} context */
      create(context) {
        return {
          /** @param {AstNode} node */
          SvelteElement(node) {
            if (node.kind !== 'html') return;
            const name = getElementName(node);
            if (!name || !GENERIC_ELEMENTS.has(name)) return;

            const attrs = node.startTag?.attributes ?? [];
            const ariaAttr = attrs.find(
              /** @param {AstNode} attr */
              (attr) => {
                const attrName = getAttrName(attr);
                return attrName === 'aria-label' || attrName === 'aria-labelledby';
              }
            );
            if (!ariaAttr) return;

            const roleAttr = attrs.find(
              /** @param {AstNode} attr */
              (attr) => getAttrName(attr) === 'role'
            );
            if (!roleAttr) {
              context.report({
                node,
                messageId: 'genericAriaLabel',
                data: { element: name, attr: getAttrName(ariaAttr) ?? 'aria-label' }
              });
              return;
            }

            const staticRole = getStaticStringAttrValue(roleAttr);
            if (staticRole !== null && INVALID_GENERIC_ROLES.has(staticRole.trim().toLowerCase())) {
              context.report({
                node,
                messageId: 'genericAriaLabel',
                data: { element: name, attr: getAttrName(ariaAttr) ?? 'aria-label' }
              });
            }
          }
        };
      }
    },

    'no-bare-numeric-status-badge': {
      meta: {
        type: 'problem',
        docs: {
          description:
            'Disallow bare numeric labels on colored StatusBadge elements without descriptive text or srLabel.'
        },
        schema: [],
        messages: {
          bareNumericStatusBadge:
            'Colored <StatusBadge> must include descriptive text (e.g. `${count} uncharged`) or an srLabel prop instead of a bare number.'
        }
      },
      /** @param {RuleContextLike} context */
      create(context) {
        const filename = context.filename ?? '';
        if (filename.endsWith('/StatusBadge.svelte') || filename.endsWith('\\StatusBadge.svelte')) {
          return {};
        }

        return {
          /** @param {AstNode} node */
          SvelteElement(node) {
            if (getElementName(node) !== 'StatusBadge') return;
            const attrs = node.startTag?.attributes ?? [];

            const toneAttr = attrs.find(
              /** @param {AstNode} attr */
              (attr) => getAttrName(attr) === 'tone'
            );
            if (!toneAttr || !isNonEmptyAttr(toneAttr)) return;

            const staticTone = getStaticStringAttrValue(toneAttr);
            if (staticTone !== null && (staticTone.trim() === '' || staticTone.trim() === 'neutral')) {
              return;
            }

            const srLabelAttr = attrs.find(
              /** @param {AstNode} attr */
              (attr) => getAttrName(attr) === 'srLabel'
            );
            if (srLabelAttr && isNonEmptyAttr(srLabelAttr)) return;

            const labelAttr = attrs.find(
              /** @param {AstNode} attr */
              (attr) => getAttrName(attr) === 'label'
            );
            if (labelAttr) {
              if (isBareNumericLabelAttr(labelAttr)) {
                context.report({ node, messageId: 'bareNumericStatusBadge' });
              }
              return;
            }

            if (hasBareNumericChildren(node)) {
              context.report({ node, messageId: 'bareNumericStatusBadge' });
            }
          }
        };
      }
    },

    'require-unmount-focus-handoff': {
      meta: {
        type: 'problem',
        docs: {
          description:
            'Require focus handoff (#lib/a11y/focusHandoff.js) when Remove or Delete buttons inside {#each} blocks mutate list state.'
        },
        schema: [],
        messages: {
          missingFocusHandoff:
            'List-item Remove/Delete button mutates list state without importing focus handoff helpers from #lib/a11y/focusHandoff.js (focusAfterRemoval, restoreFocusAfterUnmount, or handoffFocusOnUnmount).'
        }
      },
      /** @param {RuleContextLike} context */
      create(context) {
        const sourceCode = context.sourceCode;
        let hasFocusHandoffImport = false;
        let eachDepth = 0;
        /** @type {Map<string, AstNode>} */
        const scriptFunctions = new Map();
        /** @type {Array<{ node: AstNode; onclickAttr: AstNode }>} */
        const candidates = [];

        return {
          /** @param {AstNode} node */
          ImportDeclaration(node) {
            if (typeof node.source?.value === 'string' && FOCUS_HANDOFF_IMPORT_RE.test(node.source.value)) {
              hasFocusHandoffImport = true;
            }
          },
          /** @param {AstNode} node */
          FunctionDeclaration(node) {
            if (node.id?.name) {
              scriptFunctions.set(node.id.name, node);
            }
          },
          /** @param {AstNode} node */
          VariableDeclarator(node) {
            if (
              node.id?.type === 'Identifier' &&
              (node.init?.type === 'ArrowFunctionExpression' || node.init?.type === 'FunctionExpression')
            ) {
              scriptFunctions.set(node.id.name, node.init);
            }
          },
          SvelteEachBlock() {
            eachDepth += 1;
          },
          'SvelteEachBlock:exit'() {
            eachDepth -= 1;
          },
          /** @param {AstNode} node */
          SvelteElement(node) {
            if (eachDepth <= 0) return;
            const name = getElementName(node);
            if (name !== 'Button' && name !== 'button') return;

            const attrs = node.startTag?.attributes ?? [];
            const onclickAttr = attrs.find(
              /** @param {AstNode} attr */
              (attr) => getAttrName(attr) === 'onclick'
            );
            if (!onclickAttr) return;

            const label = getButtonLabel(node, sourceCode);
            const ariaLabelAttr = attrs.find(
              /** @param {AstNode} attr */
              (attr) => getAttrName(attr) === 'aria-label'
            );
            const ariaLabel = ariaLabelAttr ? sourceCode.getText(ariaLabelAttr) : '';
            if (!REMOVE_ACTION_RE.test(label) && !REMOVE_ACTION_RE.test(ariaLabel)) return;

            candidates.push({ node, onclickAttr });
          },
          'Program:exit'() {
            if (hasFocusHandoffImport) return;
            for (const { node, onclickAttr } of candidates) {
              if (onclickMutatesList(onclickAttr, sourceCode, scriptFunctions)) {
                context.report({ node, messageId: 'missingFocusHandoff' });
              }
            }
          }
        };
      }
    }
  }
};
