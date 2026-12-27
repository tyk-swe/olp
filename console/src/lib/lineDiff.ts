export type DiffLineStatus = 'unchanged' | 'added' | 'removed';

export type DiffLine = { status: DiffLineStatus; text: string };

const MAX_LCS_CELLS = 200_000;

export function diffLines(leftText: string, rightText: string): { left: DiffLine[]; right: DiffLine[] } {
  const a = leftText === '' ? [] : leftText.split('\n');
  const b = rightText === '' ? [] : rightText.split('\n');
  if (a.length === 0 && b.length === 0) return { left: [], right: [] };

  if (a.length * b.length > MAX_LCS_CELLS) {
    return {
      left: a.map((text) => ({ status: 'removed', text })),
      right: b.map((text) => ({ status: 'added', text }))
    };
  }

  const m = a.length;
  const n = b.length;
  const dp: Uint32Array[] = Array.from({ length: m + 1 }, () => new Uint32Array(n + 1));

  for (let i = m - 1; i >= 0; i--) {
    for (let j = n - 1; j >= 0; j--) {
      if (a[i] === b[j]) {
        dp[i][j] = dp[i + 1][j + 1] + 1;
      } else {
        dp[i][j] = dp[i + 1][j] >= dp[i][j + 1] ? dp[i + 1][j] : dp[i][j + 1];
      }
    }
  }

  const left: DiffLine[] = [];
  const right: DiffLine[] = [];
  let i = 0;
  let j = 0;
  while (i < m && j < n) {
    if (a[i] === b[j]) {
      left.push({ status: 'unchanged', text: a[i] });
      right.push({ status: 'unchanged', text: b[j] });
      i++;
      j++;
    } else if (dp[i + 1][j] >= dp[i][j + 1]) {
      left.push({ status: 'removed', text: a[i] });
      i++;
    } else {
      right.push({ status: 'added', text: b[j] });
      j++;
    }
  }
  while (i < m) {
    left.push({ status: 'removed', text: a[i] });
    i++;
  }
  while (j < n) {
    right.push({ status: 'added', text: b[j] });
    j++;
  }
  return { left, right };
}
