import { test } from 'node:test'
import assert from 'node:assert/strict'
import { isBluRayDisc } from '../src/utils/bluray.ts'

test('recognizes original Blu-ray and UHD Blu-ray from saved medium or an explicit disc title', () => {
  assert.equal(isBluRayDisc('medium.bluray', 'Movie 2024 1080p Blu-ray AVC'), true)
  assert.equal(isBluRayDisc('medium.uhd_bluray', 'Movie 2024 UHD 2160p HEVC'), true)
  assert.equal(isBluRayDisc('', 'Movie 2024 COMPLETE BLU-RAY'), true)
  assert.equal(isBluRayDisc(undefined, 'Movie 2024 BDMV'), true)
})

test('distinguishes Blu-ray-sourced video, REMUX and WEB-DL from discs', () => {
  assert.equal(isBluRayDisc('medium.bluray', 'Movie 2024 BluRay x265'), false)
  assert.equal(isBluRayDisc('medium.bluray', 'Movie 2024 BluRay REMUX'), false)
  assert.equal(isBluRayDisc('medium.bluray', 'Movie 2024 BDRip'), false)
  assert.equal(isBluRayDisc('medium.uhd_bluray', 'Movie 2024 UHD WEB-DL'), false)
  assert.equal(isBluRayDisc('medium.bluray', 'Movie BluRay.mkv'), false)
  assert.equal(isBluRayDisc('medium.webdl', 'Harboring 2023 WEB-DL 2160p HEVC'), false)
  assert.equal(isBluRayDisc(undefined, 'Movie BluRay'), false)
})
