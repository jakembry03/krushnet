import { useMemo, useState } from "react";
import { api, deviceLabel, deviceName, type Rule } from "../api";
import { useLookups } from "../App";
import { Badge, Empty, ErrorText, PageHeader, daysLabel, minToHHMM, useAction, useApi } from "../components/ui";

type Scope = Rule["scope"];

function initialFilter(): { scope: Scope | ""; id: number } {
  const q = new URLSearchParams(location.hash.split("?")[1] ?? "");
  const scope = q.get("scope");
  return { scope: scope === "group" || scope === "device" || scope === "global" ? scope : "", id: Number(q.get("id")) || 0 };
}

export default function Rules() {
  const { devices, groups, schedules, deviceById, groupById } = useLookups();
  const { data: rules, reload, error: loadError } = useApi<Rule[]>("/rules");
  const init = useMemo(initialFilter, []);
  const [filter, setFilter] = useState(init.scope);
  const [filterId, setFilterId] = useState(init.id);

  // New-rule form.
  const [pattern, setPattern] = useState("");
  const [action, setAction] = useState<Rule["action"]>("block");
  const [scope, setScope] = useState<Scope>(init.scope || "global");
  const [scopeId, setScopeId] = useState(init.id);
  const [scheduleId, setScheduleId] = useState(0);
  const [note, setNote] = useState("");
  const { busy, error, run } = useAction();

  const scopeLabel = (r: Rule) => {
    if (r.scope === "global") return "Everyone";
    if (r.scope === "group") return `Group: ${groupById.get(r.scope_id)?.name ?? "?"}`;
    return `Device: ${deviceName(deviceById.get(r.scope_id))}`;
  };
  const scheduleLabel = (id: number | null) => {
    if (id == null) return "Always";
    const s = schedules.find((x) => x.id === id);
    return s ? `${s.name} (${daysLabel(s.days)} ${minToHHMM(s.start_min)}–${minToHHMM(s.end_min)})` : "?";
  };

  const create = () =>
    run(async () => {
      if (scope !== "global" && !scopeId) throw new Error(`Choose a ${scope}.`);
      await api.post("/rules", { pattern, action, scope, scope_id: scope === "global" ? 0 : scopeId, schedule_id: scheduleId || null, note, enabled: true });
      setPattern("");
      setNote("");
      await reload();
    });
  const toggle = (r: Rule) =>
    run(async () => {
      await api.put(`/rules/${r.id}`, { ...r, enabled: !r.enabled });
      await reload();
    });
  const remove = (r: Rule) =>
    run(async () => {
      await api.del(`/rules/${r.id}`);
      await reload();
    });

  const shown = (rules ?? []).filter((r) => !filter || (r.scope === filter && (!filterId || r.scope_id === filterId)));

  return (
    <>
      <PageHeader title="Rules" />
      <p className="muted">
        A rule for <span className="mono">example.com</span> also covers every subdomain (<span className="mono">www.example.com</span>, <span className="mono">m.example.com</span>…).
        Device rules beat group rules, group rules beat rules for everyone, and an <em>allow</em> beats a <em>block</em> at the same level.
      </p>

      <section className="card form-card">
        <h2>Add a rule</h2>
        <div className="form-row">
          <label className="grow">
            Domain or URL
            <input value={pattern} onChange={(e) => setPattern(e.target.value)} placeholder="tiktok.com" />
          </label>
          <label>
            Action
            <select value={action} onChange={(e) => setAction(e.target.value as Rule["action"])}>
              <option value="block">Block</option>
              <option value="allow">Allow (exception)</option>
            </select>
          </label>
          <label>
            Applies to
            <select value={scope} onChange={(e) => { setScope(e.target.value as Scope); setScopeId(0); }}>
              <option value="global">Everyone</option>
              <option value="group">A group</option>
              <option value="device">One device</option>
            </select>
          </label>
          {scope === "group" && (
            <label>
              Group
              <select value={scopeId} onChange={(e) => setScopeId(Number(e.target.value))}>
                <option value={0}>Choose…</option>
                {groups.map((g) => <option key={g.id} value={g.id}>{g.name}</option>)}
              </select>
            </label>
          )}
          {scope === "device" && (
            <label>
              Device
              <select value={scopeId} onChange={(e) => setScopeId(Number(e.target.value))}>
                <option value={0}>Choose…</option>
                {[...devices]
                  .sort((a, b) => deviceName(a).localeCompare(deviceName(b), undefined, { sensitivity: "base" }))
                  .map((d) => <option key={d.id} value={d.id}>{deviceLabel(d)}</option>)}
              </select>
            </label>
          )}
          <label>
            When
            <select value={scheduleId} onChange={(e) => setScheduleId(Number(e.target.value))}>
              <option value={0}>Always</option>
              {schedules.map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}
            </select>
          </label>
        </div>
        <div className="form-row">
          <label className="grow">
            Note (optional)
            <input value={note} onChange={(e) => setNote(e.target.value)} maxLength={200} />
          </label>
          <button className="primary" onClick={create} disabled={busy || !pattern.trim()}>Add rule</button>
        </div>
        {schedules.length === 0 && <p className="hint small">Want time-based rules? Create a schedule first on the <a href="#/schedules">Schedules</a> page.</p>}
        <ErrorText>{error}</ErrorText>
      </section>

      <div className="filters">
        <select value={filter} onChange={(e) => { setFilter(e.target.value as Scope | ""); setFilterId(0); }} aria-label="Filter by scope">
          <option value="">All rules</option>
          <option value="global">Everyone</option>
          <option value="group">Group rules</option>
          <option value="device">Device rules</option>
        </select>
        {filterId > 0 && (
          <button className="link" onClick={() => setFilterId(0)}>
            Showing {filter === "group" ? groupById.get(filterId)?.name : deviceName(deviceById.get(filterId))} only · show all
          </button>
        )}
      </div>
      <ErrorText>{loadError}</ErrorText>
      {shown.length === 0 ? (
        <Empty>No rules yet.</Empty>
      ) : (
        <div className="table-wrap">
          <table>
            <thead>
              <tr><th>Domain</th><th>Action</th><th>Applies to</th><th>When</th><th>Note</th><th>On</th><th aria-label="Actions" /></tr>
            </thead>
            <tbody>
              {shown.map((r) => (
                <tr key={r.id} className={r.enabled ? undefined : "row-disabled"}>
                  <td className="mono domain">{r.pattern}</td>
                  <td><Badge kind={r.action === "block" ? "blocked" : "allowed"}>{r.action}</Badge></td>
                  <td>{scopeLabel(r)}</td>
                  <td className="small">{scheduleLabel(r.schedule_id)}</td>
                  <td className="muted small">{r.note}</td>
                  <td>
                    <input type="checkbox" checked={r.enabled} onChange={() => toggle(r)} aria-label={`Enable rule for ${r.pattern}`} />
                  </td>
                  <td className="actions"><button className="link danger" onClick={() => remove(r)}>Delete</button></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </>
  );
}
