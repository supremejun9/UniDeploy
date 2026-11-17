/** URL 分页参数安全解析：非正整数（NaN/0/负数/小数）回退默认值 */
export function pageParam(sp: URLSearchParams, key: string, fallback: number): number {
  const n = Number(sp.get(key) ?? fallback)
  return Number.isInteger(n) && n >= 1 ? n : fallback
}
