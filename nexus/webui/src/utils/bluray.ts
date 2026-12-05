const discMedia = new Set([
  'medium.bluray',
  'medium.uhd_bluray',
  'bluray',
  'blu-ray',
  'uhd blu-ray',
  '蓝光原盘',
])

const discTitle = /(?:\bBDMV\b|\bCOMPLETE[ ._-]+BLU[ ._-]*RAY\b|蓝光原盘)/i
const packagedVideo = /\b(?:REMUX|BD[ ._-]*RIP|BR[ ._-]*RIP|WEB[ ._-]*(?:DL|RIP)|X26[45]|ENCODE)\b|\.(?:mkv|mp4|avi)\s*$/i

export function isBluRayDisc(medium: string | undefined, title: string | undefined): boolean {
  const name = title?.replace(/_/g, ' ').trim() ?? ''
  if (packagedVideo.test(name)) return false
  return discMedia.has(medium?.trim().toLowerCase() ?? '') || discTitle.test(name)
}
