import { useState } from "react";
import { api, deviceName, type Device, type Lease } from "../api";
import { useLookups } from "../App";
import { Empty, ErrorText, PageHeader, pauseLabel, timeAgo, timeUntil, useAction, useApi } from "../components/ui";

function tomorrowMorning(): number {
  const d = new Date();
  d.setDate(d.getDate() + 1);
  d.setHours(7, 0, 0, 0);
  return Math.floor(d.getTime() / 1000);
}

function isRandomMAC(mac: string): boolean {
  return mac.length >= 2 && (parseInt(mac.slice(0, 2), 16) & 2) !== 0;
}

export default function Devices() {
  const { devices, groups, groupById, refresh } = useLookups();
  const [editing, setEditing] = useState<number | null>(null);
  const { error, run } = useAction();

  const pause = (d: Device, body: object) => run(async () => {
    await api.post(`/devices/${d.id}/pause`, body);
    await refresh();
  });

  return (
    <>
      <PageHeader title="Devices">
        <span className="muted">{devices.length} known</span>
      </PageHeader>
      <ErrorText>{error}</ErrorText>
      {devices.length === 0 ? (
        <Empty>No devices yet. They appear the first time they get an address or make a DNS query.</Empty>
      ) : (
        <div className="device-list">
          {devices.map((d) => {
            const paused = pauseLabel(d.paused_until);
            return (
              <article key={d.id} className={`card device ${paused ? "device-paused" : ""}`}>
                <div className="device-main">
                  <div>
                    <h2>{deviceName(d)}</h2>
                    <p className="muted small">
                      {d.ip}
                      {d.mac && <> · <span className="mono">{d.mac}</span></>}
                      {d.hostname && d.name && <> · {d.hostname}</>}
                      {" · "}seen {timeAgo(d.last_seen)}
                    </p>
                    {d.mac && isRandomMAC(d.mac) && (
                      <p className="hint small">Randomized MAC (private Wi-Fi address). If this is a known device, merge it or turn off private address on it.</p>
                    )}
                  </div>
                  <div className="device-tags">
                    <span className="tag">{groupById.get(d.group_id)?.name ?? "Default"}</span>
                    {d.alert_on_block && <span className="tag">alerts on</span>}
                    {paused && <span className="tag tag-warn">⏸ {paused}</span>}
                  </div>
                </div>
                <div className="device-actions">
                  {paused ? (
                    <button onClick={() => pause(d, { resume: true })}>Resume internet</button>
                  ) : (
                    <details className="menu">
                      <summary>Pause internet</summary>
                      <div>
                        <button onClick={() => pause(d, { minutes: 30 })}>30 minutes</button>
                        <button onClick={() => pause(d, { minutes: 60 })}>1 hour</button>
                        <button onClick={() => pause(d, { until: tomorrowMorning() })}>Until 7am tomorrow</button>
                        <button onClick={() => pause(d, { forever: true })}>Until I resume</button>
                      </div>
                    </details>
                  )}
                  <a className="button" href={`#/history?device=${d.id}`}>History</a>
                  <button onClick={() => setEditing(editing === d.id ? null : d.id)}>{editing === d.id ? "Close" : "Edit"}</button>
                </div>
                {editing === d.id && <DeviceEditor device={d} groups={groups} others={devices.filter((o) => o.id !== d.id)} onDone={() => { setEditing(null); refresh(); }} />}
              </article>
            );
          })}
        </div>
      )}
      <Leases />
    </>
  );
}

function DeviceEditor({ device, groups, others, onDone }: { device: Device; groups: { id: number; name: string }[]; others: Device[]; onDone: () => void }) {
  const [name, setName] = useState(device.name);
  const [groupId, setGroupId] = useState(device.group_id);
  const [alerts, setAlerts] = useState(device.alert_on_block);
  const [mergeInto, setMergeInto] = useState(0);
  const { busy, error, run } = useAction();

  const save = () => run(async () => {
    await api.patch(`/devices/${device.id}`, { name, group_id: groupId, alert_on_block: alerts });
    onDone();
  });
  const merge = () => {
    const target = others.find((o) => o.id === mergeInto);
    if (!target || !confirm(`Merge "${deviceName(device)}" into "${deviceName(target)}"? Its history and rules move over and this entry is removed.`)) return;
    run(async () => {
      await api.post(`/devices/${device.id}/merge`, { into: mergeInto });
      onDone();
    });
  };
  const remove = () => {
    if (!confirm(`Forget "${deviceName(device)}"? Its rules are deleted. It reappears if it uses the network again.`)) return;
    run(async () => {
      await api.del(`/devices/${device.id}`);
      onDone();
    });
  };

  return (
    <div className="editor">
      <div className="form-row">
        <label>
          Name
          <input value={name} onChange={(e) => setName(e.target.value)} placeholder={device.hostname || "e.g. Sam's iPad"} maxLength={100} />
        </label>
        <label>
          Group
          <select value={groupId} onChange={(e) => setGroupId(Number(e.target.value))}>
            {groups.map((g) => <option key={g.id} value={g.id}>{g.name}</option>)}
          </select>
        </label>
        <label className="check">
          <input type="checkbox" checked={alerts} onChange={(e) => setAlerts(e.target.checked)} /> Alert me when this device hits a block
        </label>
        <button className="primary" onClick={save} disabled={busy}>Save</button>
      </div>
      <div className="form-row">
        <label>
          Merge into another device
          <select value={mergeInto} onChange={(e) => setMergeInto(Number(e.target.value))}>
            <option value={0}>Choose…</option>
            {others.map((o) => <option key={o.id} value={o.id}>{deviceName(o)} ({o.ip})</option>)}
          </select>
        </label>
        <button onClick={merge} disabled={busy || !mergeInto}>Merge</button>
        <span className="spacer" />
        <button className="danger" onClick={remove} disabled={busy}>Forget device</button>
      </div>
      <ErrorText>{error}</ErrorText>
    </div>
  );
}

function Leases() {
  const { data: leases, reload } = useApi<Lease[]>("/leases");
  const [mac, setMac] = useState("");
  const [ip, setIp] = useState("");
  const [hostname, setHostname] = useState("");
  const { busy, error, run } = useAction();
  if (!leases) return null;
  const now = Date.now() / 1000;

  const reserve = () => run(async () => {
    await api.post("/leases", { mac, ip, hostname });
    setMac(""); setIp(""); setHostname("");
    await reload();
  });
  const remove = (l: Lease) => run(async () => {
    await api.del(`/leases/${encodeURIComponent(l.mac)}`);
    await reload();
  });

  return (
    <section className="section">
      <h2>DHCP leases &amp; reservations</h2>
      {leases.length === 0 ? (
        <Empty>No leases yet (DHCP may be disabled in config.yaml).</Empty>
      ) : (
        <div className="table-wrap">
          <table>
            <thead><tr><th>IP</th><th>MAC</th><th>Hostname</th><th>Status</th><th aria-label="Actions" /></tr></thead>
            <tbody>
              {leases.map((l) => (
                <tr key={l.mac}>
                  <td className="mono">{l.ip}</td>
                  <td className="mono">{l.mac}</td>
                  <td>{l.hostname}</td>
                  <td>{l.static ? "Reserved" : l.expires > now ? `Expires ${timeUntil(l.expires)}` : "Expired"}</td>
                  <td className="actions"><button className="link" onClick={() => remove(l)}>{l.static ? "Unreserve" : "Forget"}</button></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <div className="form-row">
        <label>MAC<input value={mac} onChange={(e) => setMac(e.target.value)} placeholder="aa:bb:cc:dd:ee:ff" /></label>
        <label>IP<input value={ip} onChange={(e) => setIp(e.target.value)} placeholder="192.168.1.20" /></label>
        <label>Hostname<input value={hostname} onChange={(e) => setHostname(e.target.value)} placeholder="optional" /></label>
        <button onClick={reserve} disabled={busy || !mac || !ip}>Reserve address</button>
      </div>
      <ErrorText>{error}</ErrorText>
    </section>
  );
}
