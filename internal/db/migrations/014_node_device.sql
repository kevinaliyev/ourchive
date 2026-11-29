-- A machine added by a paired server (phase 5) is linked to that server's device through
-- nodes.device_id (added in 011), so revoking the device shuts the machine out of the tunnel.
-- One machine per device: pairing the same server again returns its existing machine.
-- Token-enrolled machines keep device_id NULL until they move over.
CREATE UNIQUE INDEX IF NOT EXISTS idx_nodes_device_id ON nodes(device_id) WHERE device_id IS NOT NULL;
