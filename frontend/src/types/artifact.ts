export interface ArtifactRepository {
  id: string
  name: string
  description: string
  storage_path: string
  created_by: string
  created_at: string
  updated_at: string
}

export interface Artifact {
  id: string
  repository_id: string
  application_id: string | null
  application?: { id: string; name: string } | null
  file_name: string
  version: string
  size: number
  sha256: string
  content_type: string
  uploaded_by: string
  created_at: string
}
