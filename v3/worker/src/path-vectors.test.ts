// Folder-name vectors shared with the engine. The Go tests read the same file, so a
// difference between the two implementations fails on one side or the other.
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import { resolveFolder } from './names.js'

type Part = string | [string, number]
type Text = string | Part[]

interface Vector {
  name: string
  pattern?: Text
  site?: Text
  collection?: Text
  item?: Text
  date?: string
  expect?: Text
  error?: boolean
}

interface VectorFile {
  defaults: { pattern: Text; site: Text; collection: Text; item: Text; date: string }
  vectors: Vector[]
}

function text(value: Text): string {
  if (typeof value === 'string') return value
  return value.map((part) => (typeof part === 'string' ? part : part[0].repeat(part[1]))).join('')
}

const file = JSON.parse(
  readFileSync(new URL('../../fixtures/web-path-vectors.json', import.meta.url), 'utf8'),
) as VectorFile

test('the shared vector file is well formed', () => {
  assert.ok(file.vectors.length > 0)
  const names = new Set<string>()
  for (const vector of file.vectors) {
    assert.ok(vector.name !== '' && !names.has(vector.name), `duplicate or empty name: ${vector.name}`)
    names.add(vector.name)
    assert.ok((vector.expect !== undefined) !== (vector.error === true), `${vector.name}: give expect or error, not both`)
  }
})

for (const vector of file.vectors) {
  test(`path vector: ${vector.name}`, () => {
    const resolve = (): string =>
      resolveFolder(text(vector.pattern ?? file.defaults.pattern), {
        site: text(vector.site ?? file.defaults.site),
        collection: text(vector.collection ?? file.defaults.collection),
        item: text(vector.item ?? file.defaults.item),
        date: vector.date ?? file.defaults.date,
      })
    if (vector.error === true) {
      assert.throws(resolve)
      return
    }
    const expected = text(vector.expect ?? '')
    const actual = resolve()
    assert.equal(actual, expected)
    for (const segment of actual.split('/')) {
      assert.ok(Array.from(segment).length <= 150, 'a segment has more than 150 code points')
      assert.ok(Buffer.byteLength(segment, 'utf8') <= 240, 'a segment has more than 240 UTF-8 bytes')
    }
  })
}
