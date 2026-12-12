import assert from 'node:assert/strict'
import test from 'node:test'
import { sanitizeFilename, sanitizeSegment } from './names.js'

test('multibyte file names retain their extension within portable bounds', () => {
  for (const prefix of ['', '.filebridge3-', 'CON.']) {
    const name = sanitizeFilename(prefix + '界'.repeat(150) + '.stl')
    assert.ok(name.endsWith('.stl'))
    assert.ok(Buffer.byteLength(name, 'utf8') <= 240)
    assert.ok(Array.from(name).length <= 150)
    assert.ok(!name.startsWith('.filebridge3-'))
  }
})

test('recovery suffixes cannot masquerade as an existing recovery artifact', () => {
  for (const suffix of ['.~fsync-old', '.~fsync-dl']) {
    assert.equal(sanitizeSegment('model' + suffix), 'model' + suffix + '_')
  }
})
