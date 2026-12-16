import type { paths } from '#lib/management/schema.js';

const SAFE_METHODS = new Set(['GET', 'HEAD', 'OPTIONS']);

type AuthenticationPath = Extract<
  keyof paths,
  | '/api/v1/setup/status'
  | '/api/v1/setup'
  | '/api/v1/sessions'
  | '/api/v1/auth/mfa/verify'
  | '/api/v1/auth/mfa/enroll'
  | '/api/v1/invitations/accept'
  | '/api/v1/branding'
  | '/api/v1/auth/capabilities'
  | '/api/v1/oidc/login'
  | '/api/v1/saml/login'
  | '/api/v1/oidc/callback'
>;

type AuthenticationRoute = Readonly<{ method: 'GET' | 'POST'; path: AuthenticationPath }>;

const AUTHENTICATION_ROUTES = [
  { method: 'GET', path: '/api/v1/setup/status' },
  { method: 'POST', path: '/api/v1/setup' },
  { method: 'POST', path: '/api/v1/sessions' },
  { method: 'POST', path: '/api/v1/auth/mfa/verify' },
  { method: 'POST', path: '/api/v1/auth/mfa/enroll' },
  { method: 'POST', path: '/api/v1/invitations/accept' },
  { method: 'GET', path: '/api/v1/branding' },
  { method: 'GET', path: '/api/v1/auth/capabilities' },
  { method: 'GET', path: '/api/v1/oidc/login' },
  { method: 'POST', path: '/api/v1/oidc/login' },
  { method: 'POST', path: '/api/v1/saml/login' },
  { method: 'GET', path: '/api/v1/oidc/callback' }
] as const satisfies readonly AuthenticationRoute[];

function endpoint(request: Request): { method: string; pathname: string } {
  const url = new URL(request.url);
  return { method: request.method.toUpperCase(), pathname: url.pathname };
}

export function isAuthenticationEndpoint(request: Request): boolean {
  const { method, pathname } = endpoint(request);
  return AUTHENTICATION_ROUTES.some((route) => route.method === method && route.path === pathname);
}

export function isSessionValidationEndpoint(request: Request): boolean {
  const { method, pathname } = endpoint(request);
  return method === 'GET' && pathname === '/api/v1/sessions/current';
}

export function isCurrentSessionDeletion(request: Request): boolean {
  const { method, pathname } = endpoint(request);
  return method === 'DELETE' && pathname === '/api/v1/sessions/current';
}

export function isMutationRequest(request: Request): boolean {
  return !SAFE_METHODS.has(request.method.toUpperCase());
}

/** MFA endpoints are also used with a session-bound management proof. */
export function isMFAEndpoint(request: Request): boolean {
  const { method, pathname } = endpoint(request);
  return method === 'POST' && (pathname === '/api/v1/auth/mfa/verify' || pathname === '/api/v1/auth/mfa/enroll');
}
