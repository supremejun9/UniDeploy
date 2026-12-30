export type ReleaseTrainStatus =
  | 'draft'
  | 'building'
  | 'running'
  | 'paused'
  | 'success'
  | 'failed'
  | 'rolled_back'

export type ReleaseTrainItemSourceType = 'image' | 'build'

export type ReleaseTrainItemStatus =
  | 'pending'
  | 'building'
  | 'deploying'
  | 'success'
  | 'failed'
  | 'skipped'
  | 'rolled_back'

export interface ReleaseTrainItem {
  id: string
  train_id: string
  application_id: string
  source_type?: ReleaseTrainItemSourceType
  git_ref?: string
  image_tag: string
  built_image_ref?: string
  pipeline_id?: string | null
  pipeline_run_id?: string | null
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
  pipeline_run?: {
    id: string
    status: string
    provider?: string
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
    source_type?: ReleaseTrainItemSourceType
    image_tag?: string
    git_ref?: string
    wave_order: number
  }>
}
