CREATE TABLE IF NOT EXISTS build_image_reservations (
    image_ref text PRIMARY KEY,
    node_run_id uuid,
    attempt integer,
    requested_ref text,
    ordinal integer,
    CONSTRAINT ux_build_image_reservation_attempt UNIQUE (node_run_id, attempt)
);

-- Historical outputs reserve the reference without asserting which attempt last pushed it.
INSERT INTO build_image_reservations (image_ref)
SELECT DISTINCT outputs->>'IMAGE_REF'
FROM pipeline_run_nodes
WHERE node_type = 'buildkit' AND outputs->>'IMAGE_REF' <> ''
ON CONFLICT (image_ref) DO NOTHING;

CREATE INDEX IF NOT EXISTS idx_build_image_reservation_requested
    ON build_image_reservations (requested_ref, ordinal);
