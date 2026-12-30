import { useEffect, useRef, useState } from "react";
import { api, deviceName, type QueryEntry } from "../api";
import { useLookups } from "../App";
import { Badge, Empty, ErrorText, PageHeader, fmtTime, useAction } from "../components/ui";

const MAX_ROWS = 500;

export default function Live() {
  const { devices, deviceById } = useLookups();
  const [rows, setRows] = useState<QueryEntry[]>([]);
  const [paused, setPaused] = useState(false);
  const [connected, setConnected] = useState(false);
  const [deviceFilter, setDeviceFilter] = useState(0);
  const [blockedOnly, setBlockedOnly] = useState(false);
  const [search, setSearch] = useState("");
  const pausedRef = useRef(paused);
  pausedRef.current = paused;
  const { error, run } = useAction();
  const [notice, setNotice] = useState("");

  // Seed with recent history, then stream.
  useEffect(() => {
    api.get<QueryEntry[]>("/queries?limit=200").then(setRows).catch(() => {});
    let ws: WebSocket | null = null;
    let retry: ReturnType<typeof setTimeout>;
    let closed = false;
    const connect = () => {
      const proto = location.protocol === "https:" ? "wss:" : "ws:";
      ws = new WebSocket(`${proto}//${location.host}/api/live`);
      ws.onopen = () => setConnected(true);
      ws.onclose = () => {
        setConnected(false);
        if (!closed) retry = setTimeout(connect, 3000);
      };
      ws.onmessage = (ev) => {
        if (pausedRef.current) return;
        const e = JSON.parse(ev.data) as QueryEntry;
        setRows((r) => [e, ...r].slice(0, MAX_ROWS));
      };
    };
    connect();
    return () => {
      closed = true;
      clearTimeout(retry);
      ws?.close();
    };
  }, []);

  const visible = rows.filter(
    (r) =>
      (!deviceFilter || r.device_id === deviceFilter) &&
      (!blockedOnly || r.decision === "blocked") &&
      (!search || r.qname.includes(search.toLowerCase())),
  );

  const block = (e: QueryEntry, scope: "device" | "global") =>
    run(async () => {
      await api.post("/rules", {
        pattern: e.qname,
        action: "block",
        scope,
        scope_id: scope === "device" ? e.device_id : 0,
        note: "Blocked from live feed",
      });
      setNotice(`Blocked ${e.qname} ${scope === "device" ? "for " + deviceName(deviceById.get(e.device_id), e.client_ip) : "for everyone"}.`);
    });

  return (
    <>
      <PageHeader title="Live feed">
        <span className={connected ? "dot dot-on" : "dot dot-off"} aria-hidden />
        <span className="muted">{connected ? "Connected" : "Reconnecting…"}</span>
        <button onClick={() => setPaused((p) => !p)}>{paused ? "Resume" : "Pause"}</button>
      </PageHeader>
      <div className="filters">
        <select value={deviceFilter} onChange={(e) => setDeviceFilter(Number(e.target.value))} aria-label="Device">
          <option value={0}>All devices</option>
          {devices.map((d) => (
            <option key={d.id} value={d.id}>
              {deviceName(d)}
            </option>
          ))}
        </select>
        <input type="search" placeholder="Filter domains" value={search} onChange={(e) => setSearch(e.target.value)} aria-label="Filter domains" />
        <label className="check">
          <input type="checkbox" checked={blockedOnly} onChange={(e) => setBlockedOnly(e.target.checked)} /> Blocked only
        </label>
      </div>
      <ErrorText>{error}</ErrorText>
      {notice && <p className="notice">{notice}</p>}
      {visible.length === 0 ? (
        <Empty>No queries yet. Point a device's DNS at krushnet and browse something.</Empty>
      ) : (
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th>Time</th>
                <th>Device</th>
                <th>Domain</th>
                <th>Type</th>
                <th>Result</th>
                <th aria-label="Actions" />
              </tr>
            </thead>
            <tbody>
              {visible.map((r, i) => (
                <tr key={r.id || `${r.ts}-${i}`} className={r.decision === "blocked" ? "row-blocked" : undefined}>
                  <td className="mono">{fmtTime(r.ts)}</td>
                  <td>{deviceName(deviceById.get(r.device_id), r.client_ip)}</td>
                  <td className="mono domain">{r.qname}</td>
                  <td className="muted">{r.qtype}</td>
                  <td>
                    <Badge kind={r.decision}>{r.decision === "blocked" && r.reason ? `blocked · ${r.reason}` : r.decision}</Badge>
                  </td>
                  <td className="actions">
                    {r.decision !== "blocked" && (
                      <details className="menu">
                        <summary>Block</summary>
                        <div>
                          <button onClick={() => block(r, "device")}>For this device</button>
                          <button onClick={() => block(r, "global")}>For everyone</button>
                        </div>
                      </details>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </>
  );
}
