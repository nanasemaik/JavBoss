// Strm / empty-folder badge derivation shared by video and JAV cards. A video
// is a .strm entry when the API marks is_strm; a coded folder without any
// video file is marked is_empty_folder and shows 无文件 instead of STRM/地址失效.
export function strmBadgesForVideo(video) {
  if (video?.is_empty_folder) {
    const badges = [{ key: 'empty-folder', label: '无文件' }]
    if (video.strm_version === 'C') badges.push({ key: 'strm-c', label: '-C 中字' })
    return badges
  }
  if (!video?.is_strm) return []
  const badges = [{ key: 'strm', label: 'STRM' }]
  if (video.strm_version === 'C') badges.push({ key: 'strm-c', label: '-C 中字' })
  if (video.strm_available === false) badges.push({ key: 'strm-unavailable', label: '地址失效' })
  return badges
}

// For a JAV item, aggregate badges across its videos: STRM when any video is
// a .strm entry, -C when any is the Chinese-subtitled version, 地址失效 only
// when every .strm copy is unavailable, and 无文件 only when every copy is an
// empty-folder placeholder with nothing to play.
export function strmBadgesForJavItem(item) {
  const all = Array.isArray(item?.videos) ? item.videos : []
  const videos = all.filter((v) => v?.is_strm)
  const empty = all.filter((v) => v?.is_empty_folder)
  if (videos.length === 0) {
    if (empty.length === 0) return []
    const badges = [{ key: 'empty-folder', label: '无文件' }]
    if (empty.some((v) => v.strm_version === 'C')) {
      badges.push({ key: 'strm-c', label: '-C 中字' })
    }
    return badges
  }
  const badges = [{ key: 'strm', label: 'STRM' }]
  if ([...videos, ...empty].some((v) => v.strm_version === 'C')) {
    badges.push({ key: 'strm-c', label: '-C 中字' })
  }
  if (videos.every((v) => v.strm_available === false)) {
    badges.push({ key: 'strm-unavailable', label: '地址失效' })
  }
  return badges
}
