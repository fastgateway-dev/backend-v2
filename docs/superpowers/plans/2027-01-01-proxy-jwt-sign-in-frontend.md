# Sign-in with a proxy JWT (frontend) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Sign people in by themselves when FastGateway is behind an access proxy, and let an owner set up the providers.

**Architecture:** `src/lib/api/client.ts` gets a session result that tells "signed out" from "unavailable". The auth store's `checkAuth` is the only place that tries the proxy JWT. The `/sso` page splits into three sections that save on their own.

**Tech Stack:** Next.js 16 App Router, TypeScript, axios, zustand, Jest with Testing Library.

**Spec:** `docs/superpowers/specs/2027-01-01-proxy-jwt-sign-in-design.md` in backend-v2

**Repo and pull requests:** `frontend-v2`. Tasks 1–4 on `feat/proxy-jwt-sign-in`, released with backend PR B. Task 5 on `feat/system-audit-log`, after backend PR C.

## Global Constraints

- No token in `localStorage`, `sessionStorage`, a URL or a log. The flag `fg_signed_out` holds only `"1"`.
- The proxy JWT is tried only from `checkAuth`, never from the axios interceptor or `authorizedFetch`.
- The login page always shows the password form once it has finished loading.
- The sidebar entry and page title are **Sign-in**. The URL stays `/sso`.
- Copy, word for word: `You're signed out`, `Sign in again`, `Can't check your sign-in`, `Try again`.
- Each commit ends with `Co-Authored-By: Claude Opus 5.6 <noreply@anthropic.com>`. Push, open PRs and merge only when the owner asks.
- The branch passes `fastgateway-frontend-verify` before it is done. Run `npm ci` first. CI does not check frontend PRs, so paste the local results into the PR.

## Review Focus

1. **The proxy's keys are down and the owner needs the break-glass password.** Expect the password form to be reachable from the "can't check" screen and to work. Task 2.
2. **A save is in flight when the session ends and the proxy now names someone else.** Expect the save to fail and the login page to open, never the save repeated as the new person. Task 1.
3. **Signed out in one tab, then a new tab opened.** Expect the signed-out page in both. Task 2.
4. **Someone opens a deep link such as `/projects/<id>/domains` with no session.** Expect that page after the automatic sign-in, not `/projects`. Task 2.
5. **A save fails in one settings section while another has unsaved edits.** Expect the error in the first section and the edits in the other kept. Task 3.

---

### Task 1: Session results in the API client

**Files:**
- Modify: `src/lib/api/client.ts`, `client.test.ts`, `index.ts`, `auth.ts`, `src/stores/auth.ts`, `src/app/login/callback/page.tsx`
- Create: `src/lib/utils/signed-out-flag.ts`, `signed-out-flag.test.ts`

**Interfaces:**
- Produces:

```ts
export type SessionResult =
  | { status: 'ok'; accessToken: string }
  | { status: 'signed_out' }
  | { status: 'denied'; reason: string }
  | { status: 'unavailable' };
export const refreshSession: () => Promise<SessionResult>;   // replaces refreshAccessToken
export const exchangeProxyJwt: () => Promise<SessionResult>; // POST /api/v1/auth/proxy-jwt

export const isSignedOut: () => boolean;
export const markSignedOut: () => void;
export const clearSignedOut: () => void;
```

- [ ] **Step 1: Write failing tests.**
  - `refreshSession`: 200 is `ok`; 401 is `signed_out`; 500, 502, 503 and a network error are `unavailable`. Every failure drops the access token. Concurrent callers share one request.
  - `exchangeProxyJwt`: 200 is `ok` and sets the token; 401 is `signed_out`; 403 is `denied` with the body's `error`; anything else is `unavailable`. Concurrent callers share one request.
  - Interceptor: after a 401, `signed_out` goes to `/login`; `unavailable` rejects and stays on the page. In both cases the request is sent once and `/auth/proxy-jwt` is never called.
  - `authorizedFetch` returns the 401 response when the refresh is not `ok`.
  - The flag survives a module reload. All three functions do nothing when `localStorage` throws.
- [ ] **Step 2: Run** `npx jest src/lib/api/client.test.ts src/lib/utils/signed-out-flag.test.ts`. Expected: FAIL.
- [ ] **Step 3: Implement** and move every `refreshAccessToken` caller to `refreshSession`. Add `/auth/proxy-jwt` to `NO_RETRY_PATHS`.
- [ ] **Step 4: Run** Step 2, `npx tsc --noEmit` and `npx jest`. Expected: PASS.
- [ ] **Step 5: Commit:** `feat(auth): tell a signed-out session from an unavailable one`

### Task 2: Automatic sign-in, signed-out page and break-glass

**Files:**
- Modify: `src/stores/auth.ts`, `src/components/features/auth-guard.tsx`, `src/app/login/page.tsx`, `src/app/login/callback/page.tsx`, `src/types/index.ts` (`SSOPublicConfig.proxyJwtEnabled: boolean`)
- Create: `src/stores/auth.test.ts`, `src/components/features/auth-guard.test.tsx`, `src/app/login/page.test.tsx`

**Interfaces:**
- Consumes: Task 1.
- Produces: `AuthState` gains `unavailable: boolean`, `signInError: string | null` and `signInAgain(): Promise<void>`. `isLoading` and `isAuthenticated` keep their meaning.

- [ ] **Step 1: Write failing store tests.**
  - `checkAuth` with a working refresh never asks for the config or the exchange.
  - Refresh `signed_out`, JWT on, no flag: it exchanges, loads the user and is authenticated. With the flag, or JWT off: no exchange.
  - Refresh `unavailable`: `unavailable` is true, with no exchange.
  - Exchange `denied`: `signInError` is the reason. Exchange `unavailable`: `signInError` is `Can't check your sign-in`, and `unavailable` is false, so the login page opens.
  - `getCurrentUser` failing with 401 means signed out; failing any other way means `unavailable`.
  - `logout` sets the flag, even when the request fails. A password login, an exchange and the OIDC callback clear it. `signInAgain` clears it and runs `checkAuth`.
- [ ] **Step 2: Write failing component tests.**
  - `AuthGuard`: when `unavailable`, it shows `Can't check your sign-in`, a **Try again** button that runs `checkAuth`, and a link `Sign in another way` to `/login`. It does not redirect. After an exchange it shows its children and never calls the router.
  - Login page, no flag: it runs `checkAuth` once, unless `signInError` is already set, and shows a spinner meanwhile. When authenticated, it goes to `/projects`.
  - Login page, flag set: no request for a session, `You're signed out`, and **Sign in again** above the password form. That button shows only when JWT is on.
  - Login page, `signInError` or `unavailable`: the message, **Try again** and a password form that works.
- [ ] **Step 3: Run** `npx jest src/stores src/components/features/auth-guard.test.tsx src/app/login`. Expected: FAIL.
- [ ] **Step 4: Implement.**
- [ ] **Step 5: Run** Step 3, `npx tsc --noEmit` and `npm run lint`. Expected: PASS.
- [ ] **Step 6: Commit:** `feat(auth): sign in with the proxy's JWT when a page loads`

### Task 3: The Sign-in page

**Files:**
- Create: `src/lib/api/sign-in.ts`, `src/lib/utils/jwt-provider.ts` and test, and in `src/components/sign-in/`: `PolicySection.tsx`, `OidcSection.tsx`, `JwtSection.tsx`, `JwtProviderModal.tsx`, with a test for each
- Modify: `src/app/(authenticated)/sso/page.tsx` (only loads and lays out the sections), `src/types/index.ts`, `src/lib/api/index.ts`, `src/components/features/sidebar.tsx`, `src/app/(authenticated)/users/page.tsx`, `src/app/(authenticated)/profile/page.tsx`

**Interfaces:**
- Consumes: the backend endpoints of backend Task 9.
- Produces:

```ts
interface SignInPolicy { allowedDomains: string[]; allowedEmails: string[]; autoRegister: boolean; forceSSO: boolean }
interface SignInPolicyView extends SignInPolicy { hasPasswordOwner: boolean }
interface JwtProvider { label: string; header: string; issuer: string; audience: string; jwksUrl: string; emailClaim: string }
interface JwtSettings { enabled: boolean; providers: JwtProvider[] }
interface JwtTestResult { keys: number; keysError?: string; check: string; issuer?: string; audience?: string[] }

signInApi.getPolicy / updatePolicy / getJwt / updateJwt / testJwt(provider: JwtProvider)
validateJwtProvider(p: JwtProvider, others: JwtProvider[]): Partial<Record<keyof JwtProvider, string>>
describeJwtTest(r: JwtTestResult, p: JwtProvider): { ok: boolean; lines: string[] }
```

`SSOConfig` and `SSOConfigInput` lose the four policy fields.

- [ ] **Step 1: Write failing helper tests.** `validateJwtProvider`: the spec's rules, including a repeated issuer and `cookie` in any case. `describeJwtTest`: one line for each `check` and `keysError` value in backend Task 4. `audience` and `issuer` show both the expected and the received value. `no_header` says the header was not on this request and asks whether the page was opened through the proxy.
- [ ] **Step 2: Write failing component tests.**
  - Policy: it saves all four fields. It keeps today's warning about emails outside the allowed domains. Turning Force SSO on, or changing domains while it is on, asks for confirmation and says that covered people will be signed out.
  - OIDC: it sends no policy field, and sends `enabled` as ticked. A blank secret is left out.
  - JWT: add, edit and remove change only the form until **Save**. **Add provider** is off at 10. A server error shows in the section. **Test** works on unsaved values.
  - Warnings: no owner can use a password (`hasPasswordOwner` is false); JWT on with both allowlists empty. The modal says the email claim must be one people can't edit in the proxy.
  - Page: an error in one section leaves another section's edits alone.
  - Users and profile pages: `authProvider: 'jwt'` shows `Proxy`.
- [ ] **Step 3: Run** `npx jest src/components/sign-in src/lib/utils/jwt-provider.test.ts "src/app/\(authenticated\)"`. Expected: FAIL.
- [ ] **Step 4: Implement** with the existing `ui` components.
- [ ] **Step 5: Run** the full gate. Expected: PASS.
- [ ] **Step 6: Commit:** `feat(sign-in): settings for the policy, OIDC and proxy JWT`

### Task 4: Browser run behind the test proxy

**Files:** none. Put the results in both PRs.

- [ ] **Step 1: Start the stack:** both feature branches, your own Postgres, the backend in a Linux container that trusts the proxy's CA, and `e2e/servers/auth-proxy` in front of the frontend.
- [ ] **Step 2: Set up through the page:** sign in as an owner with a password, add the provider, run **Test** (expect `ok`), then again with a wrong audience (expect both values shown). Turn JWT on and save.
- [ ] **Step 3: Check each, with the access-token lifetime set to 1 minute:**
  - A new person opens a deep link and lands on it, with a new `user` account.
  - A reload stays signed in. Sign Out shows `You're signed out`, also in a new tab. **Sign in again** works.
  - After the proxy changes person, the old session ends within a minute and the new person is signed in.
  - After the proxy stops sending the header, the session ends within a minute.
  - With the JWKS server stopped and the backend restarted, a session gets `Can't check your sign-in`, and comes back when the server does. The owner can use the password meanwhile.
  - After a key rotation, sign-in works within 30 seconds.
  - Turning Force SSO on signs out a password user in another browser, and not the owner.
  - The audit table has one row per sign-in, and no token.
- [ ] **Step 4: Stop** only what you started, and report the results. The check behind the real Teleport, including what `aud` holds, is the owner's.

### Task 5: System audit log page

**Files:**
- Create: `src/components/audit/AuditLogView.tsx` and test, `src/app/(authenticated)/audit/page.tsx` and test
- Modify: `src/app/projects/[projectId]/audit/page.tsx`, `src/lib/api/audit.ts`, `src/components/features/sidebar.tsx`

**Interfaces:**
- Produces: `auditApi.listSystem`, `exportSystem` and `cleanupSystem`, with the project versions' parameters minus `projectId`. `AuditLogView(props: { title: string; list: (page: number, limit: number) => Promise<PaginatedResponse<AuditLog>>; exportCsv: () => Promise<Blob>; cleanup: (days: number) => Promise<{ deleted: number; message: string }>; exportName: string })`.

- [ ] **Step 1: Write failing tests:** the view lists, pages, exports and cleans up through its props; the system page calls the `/settings/audit` endpoints; the sidebar shows **System Audit Log** under IAM to owners only.
- [ ] **Step 2: Run** `npx jest src/components/audit "src/app/\(authenticated\)/audit"`. Expected: FAIL.
- [ ] **Step 3: Implement** by moving the project page's body into the view. The project page keeps its behaviour.
- [ ] **Step 4: Run** the full gate. Expected: PASS.
- [ ] **Step 5: Commit:** `feat(audit): system audit log page for owners`
