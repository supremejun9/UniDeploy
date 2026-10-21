/** 顶栏共用的 24px 线条图标，统一笔画与视觉尺寸。 */
export default function HeaderIcon({ kind }: { kind: 'search' | 'moon' | 'sun' | 'user' }) {
  return (
    <svg
      className="ud-header-icon"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.8"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
      focusable="false"
    >
      {kind === 'search' && (
        <>
          <circle cx="10.5" cy="10.5" r="7.5" />
          <path d="m16 16 5 5" />
        </>
      )}
      {kind === 'moon' && <path d="M20.8 14.1A9 9 0 0 1 9.9 3.2a9 9 0 1 0 10.9 10.9Z" />}
      {kind === 'sun' && (
        <>
          <circle cx="12" cy="12" r="4.2" />
          <path d="M12 2v2m0 16v2M2 12h2m16 0h2M4.9 4.9l1.4 1.4m11.4 11.4 1.4 1.4M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4" />
        </>
      )}
      {kind === 'user' && (
        <>
          <circle cx="12" cy="8" r="5" />
          <path d="M3 21c1.5-4.4 4.5-7 9-7s7.5 2.6 9 7" />
        </>
      )}
    </svg>
  )
}
