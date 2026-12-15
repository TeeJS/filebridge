// Google sends the browser back to /accounts with the outcome in the address. That page
// normally opens in a new tab, which is not signed in to FileBridge (the access token is
// kept in memory only), so the outcome must be readable without it. Only the fixed text
// below is ever shown; nothing from the address is displayed.

export interface GoogleResult {
  ok: boolean
  title: string
  message: string
}

const FAILED =
  'Google sign-in could not be completed. Start again; if it keeps failing, check the Google client settings in Accounts.'

const FAILURES = new Map<string, string>([
  ['cancelled', 'Google sign-in was cancelled or declined. Nothing was changed.'],
  [
    'browser_mismatch',
    'Google sign-in finished in a different browser from the one that started it. Start again and finish in the same browser.',
  ],
  ['access_missing', 'Google did not grant FileBridge read access to Drive. Start again and allow the access it asks for.'],
  [
    'account_changed',
    'That is a different Google account from the one already connected. Use the same account, or disconnect the current one first.',
  ],
  ['failed', FAILED],
])

/** The message for a googleError value from the address, or null when there is none. */
export function googleFailure(code: unknown): string | null {
  if (typeof code !== 'string' || code === '') return null
  return FAILURES.get(code) ?? FAILED
}

const MICROSOFT_FAILURES = new Map<string, string>([
  ['cancelled', 'The Microsoft sign-in was cancelled or declined. Nothing was changed.'],
  [
    'browser_mismatch',
    'The Microsoft sign-in finished in a different browser from the one that started it. Start again and finish in the same browser.',
  ],
  [
    'access_missing',
    'Microsoft did not give FileBridge read access to OneDrive. Check the client secret and its expiry date, then start again and accept all permissions.',
  ],
  [
    'account_changed',
    'That is a different Microsoft account from the one already connected. Use the same account, or disconnect the current one first.',
  ],
])

/** The message for a oneDriveError value from the address, or null when there is none. */
export function microsoftFailure(code: unknown): string | null {
  if (typeof code !== 'string' || code === '') return null
  return MICROSOFT_FAILURES.get(code) ?? 'The Microsoft sign-in could not be completed. Start again; if it keeps failing, check the OneDrive app settings in Accounts.'
}

/** The outcome carried by a Google or Microsoft callback address, or null for any other address. */
export function googleResult(pathname: string, search: string): GoogleResult | null {
  if (pathname.replace(/\/+$/, '') !== '/accounts') return null
  const query = new URLSearchParams(search)
  const failure = googleFailure(query.get('googleError'))
  if (failure !== null) return { ok: false, title: 'Google Drive was not connected', message: failure }
  const microsoft = microsoftFailure(query.get('oneDriveError'))
  if (microsoft !== null) return { ok: false, title: 'OneDrive was not connected', message: microsoft }
  if (query.get('connected') === 'onedrive') {
    return { ok: true, title: 'Microsoft sign-in returned', message: 'Return to Accounts in your original tab to check the connection.' }
  }
  if (query.get('connected') === 'google') {
    return { ok: true, title: 'Google sign-in returned', message: 'Return to Accounts in your original tab to check the connection.' }
  }
  return null
}
