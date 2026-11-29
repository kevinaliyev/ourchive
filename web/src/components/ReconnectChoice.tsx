/**
 * Reconnecting a machine instead of adding it twice: when a new enrollment's name matches one
 * of your own offline machines, the hub can re-key that machine so it keeps its folders, access
 * rules and settings. Used by the app's "This computer" card and the "Connect a machine" dialog.
 */
import { api, EnrollTokenResponse, NodeView } from "../api";

/**
 * The machine a new enrollment should offer to reconnect: `preferId` when it's one of yours (this
 * computer's own node), otherwise your offline machine with the same name.
 */
export function findReconnectable(nodes: NodeView[], name: string, preferId?: string): NodeView | null {
  if (preferId) {
    const own = nodes.find((n) => n.id === preferId && n.is_owner);
    if (own) return own;
  }
  const want = name.trim().toLowerCase();
  if (!want) return null;
  return nodes.find((n) => n.is_owner && n.status === "offline" && n.display_name.trim().toLowerCase() === want) ?? null;
}

/** Mints an enrollment token, reconnecting `replace` when given. */
export async function createEnrollTokenFor(name: string, replace: NodeView | null): Promise<EnrollTokenResponse> {
  const tok = await api.createEnrollToken(name, replace?.id);
  if (replace && tok.replaces?.id !== replace.id) {
    // Older hubs ignore replace_node_id and would add a second machine.
    throw new Error(
      `This hub can't reconnect machines yet. Ask its admin to update it, or choose "Add as a new machine".`,
    );
  }
  return tok;
}

export function ReconnectChoice({
  idPrefix,
  node,
  reconnect,
  onChange,
}: {
  idPrefix: string;
  node: NodeView;
  reconnect: boolean;
  onChange: (reconnect: boolean) => void;
}) {
  const folders = node.mounts.length;
  return (
    <fieldset className="choice-list">
      <legend>You already have a machine called {node.display_name}</legend>
      <label>
        <input type="radio" name={`${idPrefix}-reconnect`} checked={reconnect} onChange={() => onChange(true)} />
        <span>
          <strong>Reconnect {node.display_name}</strong> (recommended). It keeps its {folders} shared{" "}
          {folders === 1 ? "item" : "items"}, access rules and settings.
        </span>
      </label>
      <label>
        <input type="radio" name={`${idPrefix}-reconnect`} checked={!reconnect} onChange={() => onChange(false)} />
        <span>
          <strong>Add as a new machine.</strong> {node.display_name} stays in the list until you remove it.
        </span>
      </label>
    </fieldset>
  );
}
