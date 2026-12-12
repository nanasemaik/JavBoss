// Strm badge derivation shared by video and JAV cards. A video is a .strm
// entry when the API marks is_strm (derived from its fingerprint/location).
export function strmBadgesForVideo(video) {
  if (!video?.is_strm) return []
  const badges = [{ key: 'strm', label: 'STRM' }]
  if (video.strm_version === 'C') badges.push({ key: 'strm-c', label: '-C 中字' })
  if (video.strm_available === false) badges.push({ key: 'strm-unavailable', label: '地址失效' })
  return badges
}

// For a JAV item, aggregate badges across its videos: STRM when any video is
// a .strm entry, -C when any is the Chinese-subtitled version, and 地址失效
// only when every .strm copy is unavailable.
export function strmBadgesForJavItem(item) {
  const videos = Array.isArray(item?.videos) ? item.videos.filter((v) => v?.is_strm) : []
  if (videos.length === 0) return []
  const badges = [{ key: 'strm', label: 'STRM' }]
  if (videos.some((v) => v.strm_version === 'C')) badges.push({ key: 'strm-c', label: '-C 中字' })
  if (videos.every((v) => v.strm_available === false)) {
    badges.push({ key: 'strm-unavailable', label: '地址失效' })
  }
  return badges
}
