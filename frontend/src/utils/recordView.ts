export type RecordView = 'table' | 'cards'

const RECORD_VIEW_KEY = 'unideploy-records-view'

export function readRecordView(): RecordView {
  try {
    return localStorage.getItem(RECORD_VIEW_KEY) === 'cards' ? 'cards' : 'table'
  } catch {
    return 'table'
  }
}

export function saveRecordView(view: RecordView) {
  try {
    localStorage.setItem(RECORD_VIEW_KEY, view)
  } catch {
    // 隐私模式下写入失败不影响本次切换
  }
}
