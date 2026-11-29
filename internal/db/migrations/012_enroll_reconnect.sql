-- Reconnecting a machine: an enrollment token can re-key one of its owner's existing nodes
-- instead of creating a new one, so the node keeps its ID, mounts, shares and settings.
-- See docs/identity-and-devices-design.md, "Reconnecting a machine".
ALTER TABLE enrollment_tokens ADD COLUMN replace_node_id TEXT;
