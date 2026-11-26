-- Catch up outputs committed after 0060; neither claim their attempts nor change existing reservations.
INSERT INTO build_image_reservations (image_ref)
SELECT DISTINCT outputs->>'IMAGE_REF'
FROM pipeline_run_nodes
WHERE node_type = 'buildkit' AND outputs->>'IMAGE_REF' <> ''
ON CONFLICT (image_ref) DO NOTHING;

CREATE INDEX IF NOT EXISTS idx_pipeline_buildkit_image_output
    ON pipeline_run_nodes ((outputs->>'IMAGE_REF'))
    WHERE node_type = 'buildkit' AND outputs->>'IMAGE_REF' <> '';
