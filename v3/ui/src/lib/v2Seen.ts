// Reads a FileBridge 2.0 seen-ledger (seen-<job>.json from the 2.0 data folder).
// 2.0 keyed each fetched item by its URL path, the same identity 3.0 uses, so
// the keys can be imported as they are; the engine normalizes and checks them.

export interface V2SeenItem { itemId: string; at?: string }
export interface V2Seen { items: V2SeenItem[]; collections: number }

export function parseV2Seen(text: string): V2Seen {
  let data: unknown
  try {
    data = JSON.parse(text)
  } catch {
    throw new Error('This file is not valid JSON. Choose the seen-….json file from the FileBridge 2.0 data folder.')
  }
  const ledger = data as { items?: unknown; collections?: unknown } | null
  if (!ledger || typeof ledger !== 'object' || !ledger.items || typeof ledger.items !== 'object' || Array.isArray(ledger.items)) {
    throw new Error('This is not a FileBridge 2.0 seen file: it has no "items" list.')
  }
  const items: V2SeenItem[] = []
  for (const [itemId, value] of Object.entries(ledger.items as Record<string, unknown>)) {
    const raw = value && typeof value === 'object' ? (value as { at?: unknown }).at : undefined
    const when = typeof raw === 'string' ? Date.parse(raw) : NaN
    items.push(Number.isNaN(when) ? { itemId } : { itemId, at: new Date(when).toISOString() })
  }
  const collections = ledger.collections && typeof ledger.collections === 'object' ? Object.keys(ledger.collections).length : 0
  return { items, collections }
}
