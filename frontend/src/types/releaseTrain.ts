export type ReleaseTrainStatus =
  | 'draft'
  | 'running'
  | 'paused'
  | 'success'
  | 'failed'
  | 'rolled_back'

export type ReleaseTrainItemStatus =
  | 'pending'
  | 'deploying'
  | 'success'
  | 'failed'
  | 'skipped'
  | 'rolled_back'

export interface ReleaseTrainItem {
  id: string
  train_id: string
  application_id: string
  image_tag: string
  wave_order: number
  deployment_id?: string | null
  previous_deployment_id?: string | null
  status: ReleaseTrainItemStatus
  error_message?: string
  created_at: string
  updated_at: string
  application?: { id: string; name: string } | null
  deployment?: {
    id: string
    status: string
    image_tag: string
    error_message?: string
  } | null
}

export interface ReleaseTrain {
  id: string
  name: string
  description: string
  environment_id: string
  status: ReleaseTrainStatus
  current_wave: number
  auto_advance?: boolean
  created_by: string
  started_at?: string | null
  finished_at?: string | null
  created_at: string
  updated_at: string
  environment?: { id: string; name: string; is_production?: boolean } | null
  items?: ReleaseTrainItem[]
}

export interface CreateReleaseTrainPayload {
  name: string
  description?: string
  environment_id: string
  auto_advance?: boolean
  items: Array<{
    application_id: string
    image_tag: string
    wave_order: number
  }>
}
