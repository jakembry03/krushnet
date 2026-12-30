import { useEffect, useMemo, useState } from "react";
import { api, deviceName, type QueryEntry, type Stats } from "../api";
import { useLookups } from "../App";
import DailyChart from "../components/DailyChart";
import { Badge, Empty, ErrorText, PageHeader, fmtDateTime, useApi } from "../components/ui";

function initialDevice(): number {
  const q = new URLSearchParams(location.hash.split("?")[1] ?? "");
  return Number(q.get("device")) || 0;
}

const PAGE = 100;

export default function History() {
  const { devices, deviceById } = useLookups();
  const [device, setDevice] = useState(initialDevice);
  const [days, setDays] = useState(7);
  const [domain, setDomain] = useState("");
  const [decision, setDecision] = useState("");
  const [date, setDate] = useState("");
  const { data: stats, error: statsError } = useApi<Stats>(`/stats?days=${days}&device=${device}`, [days, device]);

  const [rows, setRows] = useState<QueryEntry[]>([]);
  const [more, setMore] = useState(false);
  const [error, setError] = useState("");

  const baseQuery = useMemo(() => {
    const q = new URLSearchParams({ limit: String(PAGE) });
    if (device) q.set("device", String(device));
    if (domain.trim()) q.set("domain", domain.trim());
    if (decision) q.set("decision", decision);
    if (date) {
      const from = new Date(date + "T00:00:00");
      const to = new Date(from);
      to.setDate(to.getDate() + 1);
      q.set("from", String(from.getTime()));
      q.set("to", String(to.getTime()));
    }
    return q;
  }, [device, domain, decision, date]);

  const load = async (before?: number) => {
    const q = new URLSearchParams(baseQuery);
    if (before) q.set("before", String(before));
    try {
      const page = await api.get<QueryEntry[]>(`/queries?${q}`);
      setRows((r) => (before ? [...r, ...page] : page));
      setMore(page.length === PAGE);
      setError("");
    } catch (e) {
      setError((e as Error).message);
    }
  };

  useEffect(() => {
    const t = setTimeout(() => load(), 250); // debounce typing
    return () => clearTimeout(t);
  }, [baseQuery]);

  const pct = stats && stats.total ? Math.round((stats.blocked / stats.total) * 100) : 0;

  return (
    <>
      <PageHeader title="History" />
      <div className="filters">
        <select value={device} onChange={(e) => setDevice(Number(e.target.value))} aria-label="Device">
          <option value={0}>All devices</option>
          {devices.map((d) => <option key={d.id} value={d.id}>{deviceName(d)}</option>)}
        </select>
        <select value={days} onChange={(e) => setDays(Number(e.target.value))} aria-label="Time range">
          <option value={1}>Today</option>
          <option value={7}>Last 7 days</option>
          <option value={14}>Last 14 days</option>
          <option value={30}>Last 30 days</option>
        </select>
      </div>
      <ErrorText>{statsError}</ErrorText>
      {stats && (
        <>
          <div className="stat-row">
            <div className="stat card"><span className="stat-label">Queries</span><span className="stat-value">{stats.total.toLocaleString()}</span></div>
            <div className="stat card"><span className="stat-label">Blocked</span><span className="stat-value">{stats.blocked.toLocaleString()}</span><span className="muted small">{pct}% of queries</span></div>
            <div className="stat card"><span className="stat-label">Active devices</span><span className="stat-value">{stats.devices.length}</span></div>
          </div>
          {stats.days.length > 0 && <DailyChart days={stats.days} />}
          <div className="two-col">
            <TopList title="Most visited" items={stats.top_domains.map((d) => ({ name: d.qname, value: d.total }))} onPick={setDomain} />
            <TopList title="Most blocked" items={stats.top_blocked.map((d) => ({ name: d.qname, value: d.blocked }))} onPick={(d) => { setDomain(d); setDecision("blocked"); }} blocked />
          </div>
          {!device && stats.devices.length > 0 && (
            <TopList
              title="Busiest devices"
              items={stats.devices.slice(0, 10).map((d) => ({ name: deviceName(deviceById.get(d.device_id)), value: d.total, id: d.device_id }))}
              onPick={(_, id) => id && setDevice(id)}
            />
          )}
        </>
      )}

      <section className="section">
        <h2>Search queries</h2>
        <div className="filters">
          <input type="search" placeholder="Domain contains…" value={domain} onChange={(e) => setDomain(e.target.value)} aria-label="Domain" />
          <select value={decision} onChange={(e) => setDecision(e.target.value)} aria-label="Result">
            <option value="">Any result</option>
            <option value="allowed">Allowed</option>
            <option value="cached">Cached</option>
            <option value="blocked">Blocked</option>
            <option value="error">Error</option>
          </select>
          <input type="date" value={date} onChange={(e) => setDate(e.target.value)} aria-label="Date" />
          {(domain || decision || date) && <button className="link" onClick={() => { setDomain(""); setDecision(""); setDate(""); }}>Clear</button>}
        </div>
        <ErrorText>{error}</ErrorText>
        {rows.length === 0 ? (
          <Empty>No matching queries.</Empty>
        ) : (
          <div className="table-wrap">
            <table>
              <thead><tr><th>When</th><th>Device</th><th>Domain</th><th>Type</th><th>Result</th></tr></thead>
              <tbody>
                {rows.map((r) => (
                  <tr key={r.id} className={r.decision === "blocked" ? "row-blocked" : undefined}>
                    <td className="mono small">{fmtDateTime(r.ts)}</td>
                    <td>{deviceName(deviceById.get(r.device_id), r.client_ip)}</td>
                    <td className="mono domain">{r.qname}</td>
                    <td className="muted">{r.qtype}</td>
                    <td><Badge kind={r.decision}>{r.decision === "blocked" && r.reason ? `blocked · ${r.reason}` : r.decision}</Badge></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        {more && <button className="section" onClick={() => load(rows[rows.length - 1]?.id)}>Load more</button>}
      </section>
    </>
  );
}

function TopList({ title, items, onPick, blocked = false }: { title: string; items: { name: string; value: number; id?: number }[]; onPick: (name: string, id?: number) => void; blocked?: boolean }) {
  const max = Math.max(1, ...items.map((i) => i.value));
  return (
    <section className="card toplist">
      <h2>{title}</h2>
      {items.length === 0 ? (
        <p className="muted small">Nothing yet.</p>
      ) : (
        <ol>
          {items.map((i) => (
            <li key={i.name + (i.id ?? "")}>
              <button className="link toplist-name mono" onClick={() => onPick(i.name, i.id)} title={i.name}>{i.name}</button>
              <span className="toplist-bar" aria-hidden><span style={{ width: `${(i.value / max) * 100}%`, background: blocked ? "var(--series-2)" : undefined }} /></span>
              <span className="num small">{i.value.toLocaleString()}</span>
            </li>
          ))}
        </ol>
      )}
    </section>
  );
}
