import { useState } from "react";
import { api, deviceName, type Group } from "../api";
import { useLookups } from "../App";
import { ErrorText, PageHeader, useAction } from "../components/ui";

export default function Groups() {
  const { groups, devices, refresh } = useLookups();
  const [name, setName] = useState("");
  const { busy, error, run } = useAction();

  const create = () => run(async () => {
    await api.post("/groups", { name, alert_on_block: false });
    setName("");
    await refresh();
  });
  const update = (g: Group, patch: Partial<Group>) => run(async () => {
    await api.put(`/groups/${g.id}`, { ...g, ...patch });
    await refresh();
  });
  const remove = (g: Group) => {
    if (!confirm(`Delete group "${g.name}"? Its devices move to Default and its rules are deleted.`)) return;
    run(async () => {
      await api.del(`/groups/${g.id}`);
      await refresh();
    });
  };
  const rename = (g: Group) => {
    const n = prompt("Group name", g.name);
    if (n && n.trim() && n !== g.name) update(g, { name: n.trim() });
  };

  return (
    <>
      <PageHeader title="Groups" />
      <p className="muted">Put devices in groups (for example Kids, Adults, Guests, Smart home) and write rules once for the whole group. New devices join <strong>Default</strong>.</p>
      <ErrorText>{error}</ErrorText>
      <div className="grid-cards">
        {groups.map((g) => {
          const members = devices.filter((d) => d.group_id === g.id);
          return (
            <article key={g.id} className="card">
              <h2>{g.name}</h2>
              <p className="muted small">{members.length} device{members.length === 1 ? "" : "s"}</p>
              {members.length > 0 && (
                <ul className="plain small">
                  {members.slice(0, 8).map((d) => <li key={d.id}>{deviceName(d)}</li>)}
                  {members.length > 8 && <li className="muted">and {members.length - 8} more</li>}
                </ul>
              )}
              <label className="check">
                <input type="checkbox" checked={g.alert_on_block} onChange={(e) => update(g, { alert_on_block: e.target.checked })} disabled={busy} />
                Alert me on blocked attempts
              </label>
              <div className="card-actions">
                <a className="button" href={`#/rules?scope=group&id=${g.id}`}>Rules</a>
                <button onClick={() => rename(g)}>Rename</button>
                {g.id !== 1 && <button className="danger" onClick={() => remove(g)}>Delete</button>}
              </div>
            </article>
          );
        })}
      </div>
      <div className="form-row section">
        <label>
          New group
          <input value={name} onChange={(e) => setName(e.target.value)} placeholder="e.g. Kids" maxLength={60} />
        </label>
        <button className="primary" onClick={create} disabled={busy || !name.trim()}>Add group</button>
      </div>
    </>
  );
}
