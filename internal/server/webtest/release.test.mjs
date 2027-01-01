import assert from 'node:assert/strict'
import test from 'node:test'

const {updatedAgo} = await import('../web/ui.js')

test('a release is aged in hours up to a day and then in days', () => {
  const live = Date.parse('2026-12-28T10:00:00Z'), minute = 60000, hour = 60 * minute, day = 24 * hour
  for (const [after, want] of [
    [-5 * minute, 'just now'], [0, 'just now'], [hour - 1, 'just now'],
    [hour, '1 hour ago'], [2 * hour - 1, '1 hour ago'], [2 * hour, '2 hours ago'], [day - 1, '23 hours ago'],
    [day, '1 day ago'], [2 * day - 1, '1 day ago'], [3 * day, '3 days ago'], [365 * day, '365 days ago']
  ]) assert.equal(updatedAgo('2026-12-28T10:00:00Z', live + after), 'updated ' + want)
})
