export interface BaseImageOptionLike {
  name?: string
  image_ref?: string
}

/**
 * 将基础镜像库选项按 image_ref 去重并生成唯一 value/key，避免同镜像地址被重复录入时
 * 导致 Ant Design Select / AutoComplete 虚拟列表（rc-virtual-list）因重复 key 渲染错乱。
 */
export function toUniqueBaseImageSelectOptions(
  items: BaseImageOptionLike[] | undefined,
  opts?: { includeRefInLabel?: boolean; extraValues?: string[] },
): Array<{ key: string; value: string; label: string }> {
  const byRef = new Map<string, { names: string[]; imageRef: string }>()
  for (const item of items ?? []) {
    const ref = (item.image_ref ?? '').trim()
    if (!ref) continue
    const name = (item.name ?? '').trim() || ref
    const existing = byRef.get(ref)
    if (existing) {
      if (!existing.names.includes(name)) existing.names.push(name)
    } else {
      byRef.set(ref, { names: [name], imageRef: ref })
    }
  }
  const result = Array.from(byRef.values()).map(({ names, imageRef }) => {
    const title = names.join(' / ')
    return {
      key: imageRef,
      value: imageRef,
      label: opts?.includeRefInLabel ? `${title}（${imageRef}）` : title,
    }
  })
  for (const raw of opts?.extraValues ?? []) {
    const extra = (raw ?? '').trim()
    if (extra && !byRef.has(extra)) {
      byRef.set(extra, { names: [extra], imageRef: extra })
      result.push({ key: extra, value: extra, label: extra })
    }
  }
  return result
}
