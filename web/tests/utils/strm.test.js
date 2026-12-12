import assert from 'node:assert/strict'
import test from 'node:test'
import { strmBadgesForJavItem, strmBadgesForVideo } from '../../src/utils/strm.js'

test('strm badges for a video', () => {
  assert.deepEqual(strmBadgesForVideo({}), [])
  assert.deepEqual(
    strmBadgesForVideo({ is_strm: true, strm_version: 'C', strm_available: false }).map(
      (b) => b.label
    ),
    ['STRM', '-C 中字', '地址失效']
  )
  assert.deepEqual(
    strmBadgesForVideo({ is_strm: true, strm_available: true }).map((b) => b.label),
    ['STRM']
  )
})

test('strm badges aggregate across jav videos', () => {
  assert.deepEqual(strmBadgesForJavItem({ videos: [{}, {}] }), [])
  const badges = strmBadgesForJavItem({
    videos: [
      { is_strm: true, strm_version: 'C', strm_available: false },
      { is_strm: true, strm_available: true },
    ],
  })
  assert.deepEqual(
    badges.map((b) => b.label),
    ['STRM', '-C 中字']
  )
})
