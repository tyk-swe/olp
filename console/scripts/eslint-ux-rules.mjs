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
const INTERACTIVE_TITLE_ELEMENTS = new Set(['a', 'button', 'input', 'select', 'textarea', 'summary', 'iframe']);
const INVALID_GENERIC_ROLES = new Set(['', 'generic', 'presentation', 'none']);
const NUMERIC_ONLY_RE = /^\s*[+-]?\d+(?:[.,]\d+)?%?\s*$/;
const NUMERIC_OR_WS_RE = /^[\s\d.,+%-]*$/;
const REMOVE_ACTION_RE = /\b(?:remove|delete)\b/i;
const LIST_MUTATION_RE = /\.(?:filter|splice)\s*\(/;
const FOCUS_HANDOFF_IMPORT_RE = /(?:^|\/)focusHandoff(?:\.[cm]?[jt]s)?$/;
export const BANNED_JARGON_PATTERNS = [
  { term: 'runtime generation', re: /\bruntime generations?\b/i },
  { term: 'read_payloads', re: /(?<![a-z0-9_])read_payloads(?![a-z0-9_])/i },
  { term: 'raw-vector-storage/', re: /raw-vector-storage\//i },
  { term: 'immutable revision', re: /\bimmutable revisions?\b/i },
  { term: 'authority update', re: /\bauthority updates?\b/i },
  { term: 'reconciliation pass', re: /\breconciliation pass(?:es)?\b/i },
  { term: 'reconciliation error', re: /\breconciliation errors?\b/i },
  { term: 'execution debit', re: /\bexecution debits?\b/i },
  { term: 'provisional exposure', re: /\bprovisional exposures?\b/i },
  { term: 'bound violation', re: /\bbound violations?\b/i },
  { term: 'OLP job', re: /\bOLP jobs?\b/i }
];
const COPY_BEARING_ATTRS = new Set([
  'label',
  'title',
  'caption',
  'emptyTitle',
  'emptyText',
  'loading',
  'placeholder',
  'hint',
  'description',
  'aria-label',
  'errorTitle',
  'failure',
  'submit',
  'confirmLabel',
  'body',
  'help',
  'note'
]);

/** @param {string} text */
function findBannedJargon(text) {
  for (const entry of BANNED_JARGON_PATTERNS) {
    if (entry.re.test(text)) return entry.term;
  }
  return null;
}

/**
 * @param {AstNode | null | undefined} expr
 * @returns {string[]}
 */
function collectStaticTemplateStrings(expr) {
  if (!expr) return [];
  if (expr.type === 'Literal' && typeof expr.value === 'string') return [expr.value];
  if (expr.type === 'TemplateLiteral') {
    return (expr.quasis ?? []).map(/** @param {AstNode} q */ (q) => q.value?.cooked ?? q.value?.raw ?? '');
  }
  if (expr.type === 'ConditionalExpression') {
    return [...collectStaticTemplateStrings(expr.consequent), ...collectStaticTemplateStrings(expr.alternate)];
  }
  if (expr.type === 'LogicalExpression' || expr.type === 'BinaryExpression') {
    return [...collectStaticTemplateStrings(expr.left), ...collectStaticTemplateStrings(expr.right)];
  }
  return [];
}
const FILTER_LABEL_RE = /\b(?:filter|filters|apply|search)\b/i;
const FILTER_ATTR_RE = /filter/i;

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
 * @param {AstNode} node
 * @param {SourceCodeLike} sourceCode
 */
function hasSrOnlyDescendant(node, sourceCode) {
  if (!node) return false;
  if (node.type === 'SvelteElement' && isSrOnlyElement(node, sourceCode)) return true;
  for (const child of node.children ?? []) {
    if (hasSrOnlyDescendant(child, sourceCode)) return true;
  }
  for (const child of node.body ?? []) {
    if (hasSrOnlyDescendant(child, sourceCode)) return true;
  }
  if (node.consequent && hasSrOnlyDescendant(node.consequent, sourceCode)) return true;
  if (node.alternate && hasSrOnlyDescendant(node.alternate, sourceCode)) return true;
  return false;
}

/** @param {AstNode | null | undefined} expr */
function getStaticStringExprValue(expr) {
  if (!expr) return null;
  if (expr.type === 'Literal' && typeof expr.value === 'string') {
    return expr.value.replace(/\s+/g, ' ').trim();
  }
  if (expr.type === 'TemplateLiteral' && (expr.expressions ?? []).length === 0) {
    return (expr.quasis ?? [])
      .map(/** @param {AstNode} q */ (q) => q.value?.cooked ?? q.value?.raw ?? '')
      .join('')
      .replace(/\s+/g, ' ')
      .trim();
  }
  return null;
}

/** @param {AstNode | null | undefined} expr */
function getStaticMustacheLabel(expr) {
  const staticValue = getStaticStringExprValue(expr);
  if (staticValue !== null) return staticValue;
  if (expr?.type === 'ConditionalExpression') {
    const left = getStaticStringExprValue(expr.consequent);
    const right = getStaticStringExprValue(expr.alternate);
    if (left !== null && right !== null) {
      if (left && right) return `${left}/${right}`;
      return left || right;
    }
  }
  return null;
}

/** @param {AstNode} node */
function getStaticActionLabel(node) {
  const meaningful = (node.children ?? []).filter(
    /** @param {AstNode} child */
    (child) => {
      if (child.type === 'SvelteHTMLComment') return false;
      if (child.type === 'SvelteText' && child.value.trim() === '') return false;
      if (child.type === 'SvelteElement' && getElementName(child) === 'NavIcon') return false;
      return true;
    }
  );
  if (meaningful.length === 0) return null;

  /** @type {string[]} */
  const parts = [];
  for (const child of meaningful) {
    if (child.type === 'SvelteText') {
      const text = child.value.replace(/\s+/g, ' ').trim();
      if (text) parts.push(text);
      continue;
    }
    if (child.type === 'SvelteMustacheTag') {
      const staticLabel = getStaticMustacheLabel(child.expression);
      if (staticLabel === null) return null;
      if (staticLabel) parts.push(staticLabel);
      continue;
    }
    return null;
  }

  const combined = parts.join(' ').replace(/\s+/g, ' ').trim();
  return combined || null;
}

/**
 * @param {AstNode} node
 * @returns {Set<AstNode>}
 */
function getConditionalBranchAncestors(node) {
  /** @type {Set<AstNode>} */
  const branches = new Set();
  /** @type {AstNode | null | undefined} */
  let current = node;
  while (current?.parent) {
    /** @type {AstNode} */
    const parent = current.parent;
    if (parent.type === 'SvelteIfBlock' && current !== parent.else) {
      branches.add(parent);
    } else if (parent.type === 'SvelteElseBlock') {
      branches.add(parent);
    }
    current = parent;
  }
  return branches;
}

/**
 * @param {AstNode | null | undefined} expr
 * @param {SourceCodeLike} sourceCode
 * @returns {string | null}
 */
function normalizeStaticOrTemplateExpression(expr, sourceCode) {
  if (!expr) return null;
  if (expr.type === 'Literal' && typeof expr.value === 'string') {
    const trimmed = expr.value.trim();
    return trimmed ? `lit:${trimmed}` : null;
  }
  if (expr.type === 'TemplateLiteral') {
    const quasis = expr.quasis ?? [];
    const expressions = expr.expressions ?? [];
    if (expressions.length === 0) {
      const text = quasis
        .map(/** @param {AstNode} q */ (q) => q.value?.cooked ?? q.value?.raw ?? '')
        .join('')
        .trim();
      return text ? `lit:${text}` : null;
    }
    let out = '';
    for (let i = 0; i < quasis.length; i += 1) {
      out += quasis[i].value?.cooked ?? quasis[i].value?.raw ?? '';
      if (i < expressions.length) {
        out += `\${${sourceCode.getText(expressions[i]).replace(/\s+/g, '')}}`;
      }
    }
    return `tmpl:${out}`;
  }
  return null;
}

/**
 * @param {AstNode} attr
 * @param {SourceCodeLike} sourceCode
 * @param {{ splitStaticTokens?: boolean; allowConditional?: boolean }} [options]
 * @returns {string[]}
 */
function extractIdKeysFromAttr(attr, sourceCode, options = {}) {
  const { splitStaticTokens = false, allowConditional = false } = options;
  if (attr.type === 'SvelteShorthandAttribute') {
    const name = attr.key?.name;
    return name ? [`id:${name}`] : [];
  }
  if (attr.type !== 'SvelteAttribute') return [];
  const parts = attr.value ?? [];
  if (parts.length === 0) return [];

  const staticValue = getStaticStringAttrValue(attr);
  if (staticValue !== null) {
    const trimmed = staticValue.trim();
    if (!trimmed) return [];
    if (splitStaticTokens) {
      return trimmed
        .split(/\s+/)
        .filter(Boolean)
        .map(/** @param {string} token */ (token) => `lit:${token}`);
    }
    return [`lit:${trimmed}`];
  }

  if (parts.length === 1 && parts[0].type === 'SvelteMustacheTag') {
    const expr = parts[0].expression;
    if (!expr) return [];
    if (allowConditional && expr.type === 'ConditionalExpression') {
      return [];
    }
    if (expr.type === 'Identifier') {
      if (expr.name === 'undefined' || expr.name === 'null') return [];
      return [`id:${expr.name}`];
    }
    const normalized = normalizeStaticOrTemplateExpression(expr, sourceCode);
    return normalized ? [normalized] : [];
  }

  let out = '';
  for (const part of parts) {
    if (part.type === 'SvelteLiteral') {
      out += part.value;
    } else if (part.type === 'SvelteMustacheTag' && part.expression) {
      if (allowConditional && part.expression.type === 'ConditionalExpression') {
        return [];
      }
      out += `\${${sourceCode.getText(part.expression).replace(/\s+/g, '')}}`;
    } else {
      return [];
    }
  }
  return out ? [`tmpl:${out}`] : [];
}

/**
 * @param {string[]} keys
 * @param {Map<string, Set<string>>} constBindings
 * @returns {string[]}
 */
function expandKeysWithConstBindings(keys, constBindings) {
  /** @type {Set<string>} */
  const expanded = new Set();
  /** @type {string[]} */
  const queue = [...keys];
  while (queue.length > 0) {
    const key = queue.shift();
    if (!key || expanded.has(key)) continue;
    expanded.add(key);
    if (key.startsWith('id:')) {
      const bound = constBindings.get(key.slice(3));
      if (bound) {
        for (const nextKey of bound) {
          if (!expanded.has(nextKey)) queue.push(nextKey);
        }
      }
    }
  }
  return [...expanded];
}

/**
 * @param {Set<AstNode>} targetBranches
 * @param {Set<AstNode>} controlBranches
 */
function isConditionallyRenderedRelativeTo(targetBranches, controlBranches) {
  for (const branch of targetBranches) {
    if (!controlBranches.has(branch)) return true;
  }
  return false;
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

/** @param {AstNode[]} attrs */
function hasNonFalseRequiredAttr(attrs) {
  const requiredAttr = attrs.find(
    /** @param {AstNode} attr */
    (attr) => getAttrName(attr) === 'required'
  );
  if (!requiredAttr) return false;
  if (requiredAttr.type === 'SvelteShorthandAttribute') return true;
  if (requiredAttr.type !== 'SvelteAttribute') return false;
  const parts = requiredAttr.value ?? [];
  if (parts.length === 0) return true;
  if (parts.length === 1 && parts[0].type === 'SvelteMustacheTag') {
    const expr = parts[0].expression;
    if (expr?.type === 'Literal' && (expr.value === false || expr.value === null)) return false;
    if (expr?.type === 'Identifier' && expr.name === 'undefined') return false;
  }
  return true;
}

/**
 * @param {AstNode} node
 * @param {string} token
 * @param {SourceCodeLike} sourceCode
 */
function hasClassToken(node, token, sourceCode) {
  const attrs = node.startTag?.attributes ?? [];
  const tokenRe = new RegExp(`\\b${token}\\b`);
  for (const attr of attrs) {
    if (attr.type === 'SvelteDirective' && attr.kind === 'Class' && attr.key?.name?.name === token) {
      return true;
    }
    if (getAttrName(attr) === 'class' && tokenRe.test(sourceCode.getText(attr))) {
      return true;
    }
  }
  return false;
}

/** @param {AstNode | null | undefined} node */
function unwrapChain(node) {
  let current = node;
  while (current?.type === 'ChainExpression') {
    current = current.expression;
  }
  return current;
}

/** @param {AstNode | null | undefined} callee */
function isNavigatorClipboardWriteText(callee) {
  const writeCall = unwrapChain(callee);
  if (
    !writeCall ||
    writeCall.type !== 'MemberExpression' ||
    writeCall.computed ||
    writeCall.property?.type !== 'Identifier' ||
    writeCall.property.name !== 'writeText'
  ) {
    return false;
  }

  const clipboardAccess = unwrapChain(writeCall.object);
  if (
    !clipboardAccess ||
    clipboardAccess.type !== 'MemberExpression' ||
    clipboardAccess.computed ||
    clipboardAccess.property?.type !== 'Identifier' ||
    clipboardAccess.property.name !== 'clipboard'
  ) {
    return false;
  }

  const navigatorExpr = unwrapChain(clipboardAccess.object);
  if (!navigatorExpr) return false;
  if (navigatorExpr.type === 'Identifier' && navigatorExpr.name === 'navigator') {
    return true;
  }
  return (
    navigatorExpr.type === 'MemberExpression' &&
    !navigatorExpr.computed &&
    navigatorExpr.property?.type === 'Identifier' &&
    navigatorExpr.property.name === 'navigator' &&
    navigatorExpr.object?.type === 'Identifier' &&
    (navigatorExpr.object.name === 'window' || navigatorExpr.object.name === 'globalThis')
  );
}

/** @type {import('eslint').ESLint.Plugin} */
export const consoleUxPlugin = {
  meta: { name: 'console-ux' },
  rules: {
    'require-form-field-required': {
      meta: {
        type: 'problem',
        docs: {
          description:
            'Require <FormField> to pass required when a nested control sets required so the visual required marker renders.'
        },
        schema: [],
        messages: {
          missingFormFieldRequired:
            '<FormField> wraps a required control without setting required. Pass required (or required={...}) on <FormField> so the visual required marker renders and forwards required via controlAttributes.'
        }
      },
      /** @param {RuleContextLike} context */
      create(context) {
        const filename = context.filename ?? '';
        if (filename.endsWith('/FormField.svelte') || filename.endsWith('\\FormField.svelte')) {
          return {};
        }

        /** @type {Array<{ node: AstNode; hasRequired: boolean }>} */
        const formFieldStack = [];
        /** @type {Set<AstNode>} */
        const reported = new Set();

        return {
          /** @param {AstNode} node */
          SvelteElement(node) {
            const name = getElementName(node);
            const attrs = node.startTag?.attributes ?? [];
            if (name === 'FormField') {
              formFieldStack.push({ node, hasRequired: hasNonFalseRequiredAttr(attrs) });
              return;
            }

            if (formFieldStack.length === 0) return;
            const currentFormField = formFieldStack[formFieldStack.length - 1];
            if (currentFormField.hasRequired || reported.has(currentFormField.node)) return;

            if (hasNonFalseRequiredAttr(attrs)) {
              reported.add(currentFormField.node);
              context.report({ node: currentFormField.node, messageId: 'missingFormFieldRequired' });
            }
          },
          /** @param {AstNode} node */
          'SvelteElement:exit'(node) {
            if (getElementName(node) === 'FormField') {
              formFieldStack.pop();
            }
          }
        };
      }
    },

    'no-dangling-aria-controls': {
      meta: {
        type: 'problem',
        docs: {
          description:
            'Disallow unconditional aria-controls attributes pointing to elements conditionally rendered inside Svelte {#if} blocks.'
        },
        schema: [],
        messages: {
          danglingAriaControls:
            'aria-controls references a target inside a Svelte {#if} block unconditionally. Guard it (e.g. aria-controls={open ? panelId : undefined}) or keep the target mounted with hidden.'
        }
      },
      /** @param {RuleContextLike} context */
      create(context) {
        const sourceCode = context.sourceCode;
        /** @type {Map<string, Set<string>>} */
        const constBindings = new Map();
        /** @type {Array<{ node: AstNode; rawKeys: string[]; branches: Set<AstNode> }>} */
        const targets = [];
        /** @type {Array<{ node: AstNode; rawKeys: string[]; branches: Set<AstNode> }>} */
        const controls = [];

        /**
         * @param {string} name
         * @param {AstNode | null | undefined} init
         */
        function recordConstBinding(name, init) {
          if (!init) return;
          const key =
            init.type === 'Identifier' && init.name !== 'undefined' && init.name !== 'null'
              ? `id:${init.name}`
              : normalizeStaticOrTemplateExpression(init, sourceCode);
          if (!key) return;
          let existing = constBindings.get(name);
          if (!existing) {
            existing = new Set();
            constBindings.set(name, existing);
          }
          existing.add(key);
        }

        return {
          /** @param {AstNode} node */
          SvelteConstTag(node) {
            const decl = node.declaration;
            if (decl?.type === 'VariableDeclarator' && decl.id?.type === 'Identifier') {
              recordConstBinding(decl.id.name, decl.init);
            }
          },
          /** @param {AstNode} node */
          VariableDeclarator(node) {
            if (node.parent?.type === 'VariableDeclaration' && node.parent.kind === 'const') {
              if (node.id?.type === 'Identifier') {
                recordConstBinding(node.id.name, node.init);
              }
            }
          },
          /** @param {AstNode} node */
          SvelteElement(node) {
            const attrs = node.startTag?.attributes ?? [];
            /** @type {Set<AstNode> | null} */
            let branches = null;

            for (const attr of attrs) {
              const attrName = getAttrName(attr);
              if (attrName === 'id') {
                const rawKeys = extractIdKeysFromAttr(attr, sourceCode);
                if (rawKeys.length > 0) {
                  branches ??= getConditionalBranchAncestors(node);
                  targets.push({ node, rawKeys, branches });
                }
              } else if (attrName === 'aria-controls') {
                const rawKeys = extractIdKeysFromAttr(attr, sourceCode, {
                  splitStaticTokens: true,
                  allowConditional: true
                });
                if (rawKeys.length > 0) {
                  branches ??= getConditionalBranchAncestors(node);
                  controls.push({ node: attr, rawKeys, branches });
                }
              }
            }
          },
          'Program:exit'() {
            if (controls.length === 0 || targets.length === 0) return;

            /** @type {Map<string, Array<{ node: AstNode; branches: Set<AstNode> }>>} */
            const targetsByKey = new Map();
            for (const target of targets) {
              const keys = expandKeysWithConstBindings(target.rawKeys, constBindings);
              for (const key of keys) {
                let list = targetsByKey.get(key);
                if (!list) {
                  list = [];
                  targetsByKey.set(key, list);
                }
                list.push({ node: target.node, branches: target.branches });
              }
            }

            for (const control of controls) {
              const keys = expandKeysWithConstBindings(control.rawKeys, constBindings);
              /** @type {Set<{ node: AstNode; branches: Set<AstNode> }>} */
              const matchedTargets = new Set();
              for (const key of keys) {
                const list = targetsByKey.get(key);
                if (!list) continue;
                for (const entry of list) {
                  matchedTargets.add(entry);
                }
              }
              if (matchedTargets.size === 0) continue;

              const hasAlwaysMountedTarget = [...matchedTargets].some(
                (entry) => !isConditionallyRenderedRelativeTo(entry.branches, control.branches)
              );
              if (!hasAlwaysMountedTarget) {
                context.report({ node: control.node, messageId: 'danglingAriaControls' });
              }
            }
          }
        };
      }
    },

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

    'require-repeated-button-context': {
      meta: {
        type: 'problem',
        docs: {
          description:
            'Require srContext, aria-label, aria-labelledby, or an .sr-only child on static-label Buttons and links inside repeated containers.'
        },
        schema: [],
        messages: {
          missingRepeatedButtonContext:
            'Repeated "{{label}}" <Button> must include contextual labeling via srContext (preferred), aria-label, aria-labelledby, or an .sr-only child so screen reader users can tell which item it controls.',
          missingRepeatedLinkContext:
            'Repeated "{{label}}" <a> link must include contextual labeling via an .sr-only child (preferred), aria-label, or aria-labelledby so screen reader users can tell which item it targets.'
        }
      },
      /** @param {RuleContextLike} context */
      create(context) {
        const filename = context.filename ?? '';
        if (filename.endsWith('/Button.svelte') || filename.endsWith('\\Button.svelte')) {
          return {};
        }
        const sourceCode = context.sourceCode;
        let eachDepth = 0;
        let queryTableDepth = 0;
        /** @type {boolean[]} */
        const snippetIsRowStack = [];
        let queryTableRowDepth = 0;

        return {
          SvelteEachBlock() {
            eachDepth += 1;
          },
          'SvelteEachBlock:exit'() {
            eachDepth -= 1;
          },
          'SvelteEachBlock > SvelteElseBlock'() {
            eachDepth -= 1;
          },
          'SvelteEachBlock > SvelteElseBlock:exit'() {
            eachDepth += 1;
          },
          /** @param {AstNode} node */
          SvelteSnippetBlock(node) {
            const isQueryTableRow = queryTableDepth > 0 && node.id?.name === 'row';
            snippetIsRowStack.push(isQueryTableRow);
            if (isQueryTableRow) queryTableRowDepth += 1;
          },
          'SvelteSnippetBlock:exit'() {
            if (snippetIsRowStack.pop()) queryTableRowDepth -= 1;
          },
          /** @param {AstNode} node */
          SvelteElement(node) {
            const name = getElementName(node);
            if (name === 'QueryTable') {
              queryTableDepth += 1;
              return;
            }
            if (name !== 'Button' && name !== 'a') return;
            if (eachDepth === 0 && queryTableRowDepth === 0) return;

            const staticLabel = getStaticActionLabel(node);
            if (!staticLabel) return;

            const attrs = node.startTag?.attributes ?? [];
            const hasContextAttr = attrs.some(
              /** @param {AstNode} attr */
              (attr) => {
                const attrName = getAttrName(attr);
                return (
                  ((name === 'Button' && attrName === 'srContext') ||
                    attrName === 'aria-label' ||
                    attrName === 'aria-labelledby') &&
                  isNonEmptyAttr(attr)
                );
              }
            );
            if (hasContextAttr) return;

            if (
              (node.children ?? []).some(
                /** @param {AstNode} child */ (child) => hasSrOnlyDescendant(child, sourceCode)
              )
            ) {
              return;
            }

            context.report({
              node,
              messageId: name === 'Button' ? 'missingRepeatedButtonContext' : 'missingRepeatedLinkContext',
              data: { label: staticLabel }
            });
          },
          /** @param {AstNode} node */
          'SvelteElement:exit'(node) {
            if (getElementName(node) === 'QueryTable') {
              queryTableDepth -= 1;
            }
          }
        };
      }
    },

    'no-noninteractive-title': {
      meta: {
        type: 'problem',
        docs: {
          description:
            'Disallow HTML title attributes on non-interactive HTML elements so details remain accessible to keyboard, screen reader, and touch users.'
        },
        schema: [],
        messages: {
          noninteractiveTitle:
            'Avoid HTML title tooltips on non-interactive <{{element}}> elements. Use InfoPopover (#lib/components/InfoPopover.svelte) or TruncatedValue (#lib/components/TruncatedValue.svelte) instead.'
        }
      },
      /** @param {RuleContextLike} context */
      create(context) {
        return {
          /** @param {AstNode} node */
          SvelteElement(node) {
            if (node.kind !== 'html') return;
            const name = getElementName(node);
            if (!name || INTERACTIVE_TITLE_ELEMENTS.has(name.toLowerCase())) return;

            const attrs = node.startTag?.attributes ?? [];
            const titleAttr = attrs.find(
              /** @param {AstNode} attr */
              (attr) => getAttrName(attr) === 'title'
            );
            if (!titleAttr || !isNonEmptyAttr(titleAttr)) return;

            context.report({ node: titleAttr, messageId: 'noninteractiveTitle', data: { element: name } });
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
    },

    'no-backend-jargon': {
      meta: {
        type: 'problem',
        docs: { description: 'Disallow internal backend jargon in Svelte template text and copy-bearing attributes.' },
        schema: [],
        messages: {
          bannedJargon:
            'Avoid internal backend jargon "{{term}}" in user-facing template copy. Use plain operator language instead.'
        }
      },
      /** @param {RuleContextLike} context */
      create(context) {
        return {
          /** @param {AstNode} node */
          SvelteText(node) {
            if (typeof node.value !== 'string') return;
            const term = findBannedJargon(node.value);
            if (term) {
              context.report({ node, messageId: 'bannedJargon', data: { term } });
            }
          },
          /** @param {AstNode} node */
          SvelteAttribute(node) {
            const attrName = getAttrName(node);
            if (!attrName || !COPY_BEARING_ATTRS.has(attrName)) return;
            const staticValue = getStaticStringAttrValue(node);
            if (staticValue !== null) {
              const term = findBannedJargon(staticValue);
              if (term) {
                context.report({ node, messageId: 'bannedJargon', data: { term } });
              }
              return;
            }
            for (const part of node.value ?? []) {
              if (part.type === 'SvelteLiteral' && typeof part.value === 'string') {
                const term = findBannedJargon(part.value);
                if (term) {
                  context.report({ node, messageId: 'bannedJargon', data: { term } });
                  return;
                }
              } else if (part.type === 'SvelteMustacheTag') {
                for (const text of collectStaticTemplateStrings(part.expression)) {
                  const term = findBannedJargon(text);
                  if (term) {
                    context.report({ node, messageId: 'bannedJargon', data: { term } });
                    return;
                  }
                }
              }
            }
          },
          /** @param {AstNode} node */
          SvelteMustacheTag(node) {
            if (node.parent?.type === 'SvelteAttribute') return;
            for (const text of collectStaticTemplateStrings(node.expression)) {
              const term = findBannedJargon(text);
              if (term) {
                context.report({ node, messageId: 'bannedJargon', data: { term } });
                return;
              }
            }
          }
        };
      }
    },

    'require-filtered-table-status': {
      meta: {
        type: 'problem',
        docs: {
          description:
            'Require QueryTable components paired with filter forms to pass filtering or resultStatus for live status announcements.'
        },
        schema: [],
        messages: {
          missingFilteredTableStatus:
            'Filtered <QueryTable> must pass filtering or resultStatus so screen reader users receive live status announcements when filters change.'
        }
      },
      /** @param {RuleContextLike} context */
      create(context) {
        const filename = context.filename ?? '';
        if (filename.endsWith('/QueryTable.svelte') || filename.endsWith('\\QueryTable.svelte')) {
          return {};
        }

        const sourceCode = context.sourceCode;
        let hasFilterForm = false;
        /** @type {Array<{ isFilterBar: boolean }>} */
        const formStack = [];
        /** @type {AstNode[]} */
        const uncheckedQueryTables = [];

        return {
          /** @param {AstNode} node */
          SvelteElement(node) {
            const name = getElementName(node);
            const attrs = node.startTag?.attributes ?? [];

            if (name === 'QueryTable') {
              const attrNames = new Set(attrs.map(getAttrName).filter(Boolean));
              if (!attrNames.has('filtering') && !attrNames.has('resultStatus')) {
                uncheckedQueryTables.push(node);
              }
              return;
            }

            if (node.kind === 'html' && name === 'form') {
              const ariaLabelAttr = attrs.find(
                /** @param {AstNode} attr */
                (attr) => getAttrName(attr) === 'aria-label'
              );
              const ariaLabelText = ariaLabelAttr ? sourceCode.getText(ariaLabelAttr) : '';
              const isFilterBar = hasClassToken(node, 'filter-bar', sourceCode);
              if (hasClassToken(node, 'filters', sourceCode) || FILTER_ATTR_RE.test(ariaLabelText)) {
                hasFilterForm = true;
              }
              formStack.push({ isFilterBar });
              return;
            }

            if (hasFilterForm || !formStack.some((entry) => entry.isFilterBar)) return;

            if (name === 'FormActions') {
              const submitAttr = attrs.find(
                /** @param {AstNode} attr */
                (attr) => getAttrName(attr) === 'submit'
              );
              if (submitAttr && FILTER_LABEL_RE.test(sourceCode.getText(submitAttr))) {
                hasFilterForm = true;
              }
              return;
            }

            if (name === 'Button' || (node.kind === 'html' && name === 'button')) {
              const typeAttr = attrs.find(
                /** @param {AstNode} attr */
                (attr) => getAttrName(attr) === 'type'
              );
              const staticType = typeAttr ? getStaticStringAttrValue(typeAttr) : null;
              const isSubmit = staticType === 'submit' || (node.kind === 'html' && !typeAttr);
              if (isSubmit && FILTER_LABEL_RE.test(getButtonLabel(node, sourceCode))) {
                hasFilterForm = true;
              }
              return;
            }

            if (name === 'InputField' || (node.kind === 'html' && name === 'input')) {
              const typeAttr = attrs.find(
                /** @param {AstNode} attr */
                (attr) => getAttrName(attr) === 'type'
              );
              if (typeAttr && getStaticStringAttrValue(typeAttr)?.trim().toLowerCase() === 'search') {
                hasFilterForm = true;
              }
            }
          },
          /** @param {AstNode} node */
          'SvelteElement:exit'(node) {
            if (node.kind === 'html' && getElementName(node) === 'form') {
              formStack.pop();
            }
          },
          'Program:exit'() {
            if (!hasFilterForm) return;
            for (const tableNode of uncheckedQueryTables) {
              context.report({ node: tableNode, messageId: 'missingFilteredTableStatus' });
            }
          }
        };
      }
    },

    'no-direct-clipboard-write': {
      meta: {
        type: 'problem',
        docs: {
          description:
            'Disallow direct navigator.clipboard.writeText calls outside CopyButton.svelte so copy actions announce status politely.'
        },
        schema: [],
        messages: {
          noDirectClipboardWrite:
            'Use CopyButton (#lib/components/CopyButton.svelte) instead of calling navigator.clipboard.writeText directly so copy feedback is announced via a persistent role="status" live region.'
        }
      },
      /** @param {RuleContextLike} context */
      create(context) {
        const filename = context.filename ?? '';
        if (filename.endsWith('/CopyButton.svelte') || filename.endsWith('\\CopyButton.svelte')) {
          return {};
        }

        return {
          /** @param {AstNode} node */
          CallExpression(node) {
            if (isNavigatorClipboardWriteText(node.callee)) {
              context.report({ node, messageId: 'noDirectClipboardWrite' });
            }
          }
        };
      }
    }
  }
};
