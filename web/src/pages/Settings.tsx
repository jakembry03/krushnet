import { useEffect, useState } from "react";
import { api, type NotifierConfig, type NotifiersResponse, type Settings as SettingsT, type Status } from "../api";
import { ErrorText, PageHeader, useAction, useApi } from "../components/ui";

const CHANNEL_LABEL: Record<string, string> = { email: "Email", ntfy: "ntfy", pushover: "Pushover", discord: "Discord" };
const TYPE_LABEL: Record<string, string> = {
  new_device: "New device joins",
  blocked: "Blocked attempt (devices/groups with alerts on)",
  upstream_down: "Upstream DNS down / recovered",
  disk: "Disk space low",
};

export default function Settings() {
  return (
    <>
      <PageHeader title="Settings" />
      <StatusPanel />
      <General />
      <Notifications />
      <Password />
    </>
  );
}

function fmtUptime(s: number): string {
  const d = Math.floor(s / 86400), h = Math.floor((s % 86400) / 3600), m = Math.floor((s % 3600) / 60);
  return d ? `${d}d ${h}h` : h ? `${h}h ${m}m` : `${m}m`;
}

function StatusPanel() {
  const { data: st } = useApi<Status>("/status");
  if (!st) return null;
  return (
    <section className="card section">
      <h2>System</h2>
      <dl className="kv">
        <dt>Version</dt><dd>{st.version}</dd>
        <dt>Uptime</dt><dd>{fmtUptime(st.uptime_s)}</dd>
        <dt>DHCP server</dt><dd>{st.dhcp_enabled ? "On" : "Off (devices must be pointed at krushnet manually)"}</dd>
        <dt>Cached answers</dt><dd>{st.cache_entries.toLocaleString()}</dd>
        {st.log_dropped > 0 && (<><dt>Dropped log entries</dt><dd>{st.log_dropped}</dd></>)}
        <dt>Upstream DNS</dt>
        <dd>
          <ul className="plain">
            {st.upstreams.map((u) => (
              <li key={u.name}>
                <span className={u.healthy ? "status-good" : "status-critical"}>{u.healthy ? "✓ Healthy" : "✕ Down"}</span> {u.name}
                {u.last_error && !u.healthy && <span className="muted small"> · {u.last_error}</span>}
              </li>
            ))}
          </ul>
        </dd>
      </dl>
    </section>
  );
}

function General() {
  const { data, setData } = useApi<SettingsT>("/settings");
  const [days, setDays] = useState(30);
  const [guard, setGuard] = useState(true);
  const [saved, setSaved] = useState(false);
  const { busy, error, run } = useAction();
  useEffect(() => {
    if (data) {
      setDays(data.retention_days);
      setGuard(data.bypass_guard);
    }
  }, [data]);
  if (!data) return null;
  const save = () => run(async () => {
    setData(await api.put<SettingsT>("/settings", { retention_days: days, bypass_guard: guard }));
    setSaved(true);
    setTimeout(() => setSaved(false), 2000);
  });
  return (
    <section className="card section">
      <h2>General</h2>
      <div className="form-row">
        <label>
          Keep browsing history for
          <span className="inline">
            <input type="number" min={1} max={3650} value={days} onChange={(e) => setDays(Number(e.target.value))} style={{ width: "6rem" }} /> days
          </span>
        </label>
      </div>
      <label className="check">
        <input type="checkbox" checked={guard} onChange={(e) => setGuard(e.target.checked)} />
        Bypass guard: block encrypted-DNS services (DNS-over-HTTPS), Firefox's automatic DoH and iCloud Private Relay so devices can't route around krushnet
      </label>
      <details className="small">
        <summary>Domains the bypass guard blocks ({data.guard_domains.length})</summary>
        <p className="mono muted">{data.guard_domains.join(", ")}</p>
        <p className="muted">To let one device use one of these, add an Allow rule for it.</p>
      </details>
      <p className="muted small">Timezone for schedules: {data.timezone}</p>
      <div className="form-row">
        <button className="primary" onClick={save} disabled={busy}>Save</button>
        {saved && <span className="notice">Saved.</span>}
      </div>
      <ErrorText>{error}</ErrorText>
    </section>
  );
}

function Notifications() {
  const { data, setData } = useApi<NotifiersResponse>("/notifiers");
  const [cfg, setCfg] = useState<NotifierConfig | null>(null);
  const [toText, setToText] = useState("");
  const [testResult, setTestResult] = useState<Record<string, string>>({});
  const { busy, error, run } = useAction();
  useEffect(() => {
    if (data) {
      setCfg(data.config);
      setToText((data.config.email.to ?? []).join(", "));
    }
  }, [data]);
  if (!data || !cfg) return null;

  const set = <K extends keyof NotifierConfig>(k: K, v: Partial<NotifierConfig[K]>) =>
    setCfg({ ...cfg, [k]: { ...(cfg[k] as object), ...v } });
  const routed = (type: string, ch: string) => cfg.routes?.[type]?.[ch] ?? true;
  const setRoute = (type: string, ch: string, on: boolean) => {
    const routes = { ...(cfg.routes ?? {}) };
    const row = { ...(routes[type] ?? Object.fromEntries(data.channels.map((c) => [c, true]))) };
    row[ch] = on;
    routes[type] = row;
    setCfg({ ...cfg, routes });
  };
  const save = () => run(async () => {
    const to = toText.split(",").map((s) => s.trim()).filter(Boolean);
    const res = await api.put<NotifiersResponse>("/notifiers", { ...cfg, email: { ...cfg.email, to } });
    setData(res);
  });
  const test = async (ch: string) => {
    setTestResult((r) => ({ ...r, [ch]: "Sending…" }));
    try {
      await api.post("/notifiers/test", { channel: ch });
      setTestResult((r) => ({ ...r, [ch]: "✓ Sent" }));
    } catch (e) {
      setTestResult((r) => ({ ...r, [ch]: "✕ " + (e as Error).message }));
    }
  };
  const enabledSaved = (ch: string) => (data.config as unknown as Record<string, { enabled: boolean }>)[ch]?.enabled;
  const secret = "Leave as ●●●● to keep the saved value";

  return (
    <section className="card section">
      <h2>Notifications</h2>
      <p className="muted small">Every alert also appears on the Alerts page. Save before sending a test.</p>

      <fieldset className="channel">
        <legend><label className="check"><input type="checkbox" checked={cfg.ntfy.enabled} onChange={(e) => set("ntfy", { enabled: e.target.checked })} /> ntfy (phone push)</label></legend>
        <div className="form-row">
          <label>Server<input value={cfg.ntfy.server} onChange={(e) => set("ntfy", { server: e.target.value })} placeholder="https://ntfy.sh" /></label>
          <label>Topic<input value={cfg.ntfy.topic} onChange={(e) => set("ntfy", { topic: e.target.value })} placeholder="a long, unguessable topic name" /></label>
          <label>Access token<input type="password" value={cfg.ntfy.token} onChange={(e) => set("ntfy", { token: e.target.value })} placeholder="optional" title={secret} /></label>
        </div>
        <p className="hint small">On the public ntfy.sh server anyone who knows the topic can read it. Use a long random topic, or a token-protected server.</p>
      </fieldset>

      <fieldset className="channel">
        <legend><label className="check"><input type="checkbox" checked={cfg.pushover.enabled} onChange={(e) => set("pushover", { enabled: e.target.checked })} /> Pushover</label></legend>
        <div className="form-row">
          <label>App token<input type="password" value={cfg.pushover.app_token} onChange={(e) => set("pushover", { app_token: e.target.value })} title={secret} /></label>
          <label>User key<input type="password" value={cfg.pushover.user_key} onChange={(e) => set("pushover", { user_key: e.target.value })} title={secret} /></label>
        </div>
      </fieldset>

      <fieldset className="channel">
        <legend><label className="check"><input type="checkbox" checked={cfg.discord.enabled} onChange={(e) => set("discord", { enabled: e.target.checked })} /> Discord</label></legend>
        <div className="form-row">
          <label className="grow">Webhook URL<input type="password" value={cfg.discord.webhook_url} onChange={(e) => set("discord", { webhook_url: e.target.value })} placeholder="https://discord.com/api/webhooks/…" title={secret} /></label>
        </div>
      </fieldset>

      <fieldset className="channel">
        <legend><label className="check"><input type="checkbox" checked={cfg.email.enabled} onChange={(e) => set("email", { enabled: e.target.checked })} /> Email (SMTP)</label></legend>
        <div className="form-row">
          <label>SMTP host<input value={cfg.email.host} onChange={(e) => set("email", { host: e.target.value })} placeholder="smtp.gmail.com" /></label>
          <label>Port<input type="number" value={cfg.email.port || ""} onChange={(e) => set("email", { port: Number(e.target.value) })} placeholder="587" style={{ width: "6rem" }} /></label>
          <label>Username<input value={cfg.email.username} onChange={(e) => set("email", { username: e.target.value })} autoComplete="off" /></label>
          <label>Password<input type="password" value={cfg.email.password} onChange={(e) => set("email", { password: e.target.value })} autoComplete="new-password" title={secret} /></label>
        </div>
        <div className="form-row">
          <label>From<input value={cfg.email.from} onChange={(e) => set("email", { from: e.target.value })} placeholder="you@gmail.com" /></label>
          <label className="grow">To (comma separated)<input value={toText} onChange={(e) => setToText(e.target.value)} /></label>
        </div>
        <label className="check small"><input type="checkbox" checked={cfg.email.allow_tls12} onChange={(e) => set("email", { allow_tls12: e.target.checked })} /> Allow TLS 1.2 (only if your mail server doesn't support TLS 1.3)</label>
        <p className="hint small">For Gmail, create an app password (Google Account → Security → App passwords) and use port 587.</p>
      </fieldset>

      <h3>Which alerts go where</h3>
      <div className="table-wrap">
        <table className="routes">
          <thead><tr><th>Alert</th>{data.channels.map((c) => <th key={c}>{CHANNEL_LABEL[c] ?? c}</th>)}</tr></thead>
          <tbody>
            {data.types.map((t) => (
              <tr key={t}>
                <td>{TYPE_LABEL[t] ?? t}</td>
                {data.channels.map((c) => (
                  <td key={c}><input type="checkbox" checked={routed(t, c)} onChange={(e) => setRoute(t, c, e.target.checked)} aria-label={`${TYPE_LABEL[t] ?? t} via ${CHANNEL_LABEL[c] ?? c}`} /></td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>
      </div>

      <div className="form-row">
        <button className="primary" onClick={save} disabled={busy}>Save notifications</button>
      </div>
      <ErrorText>{error}</ErrorText>
      <div className="form-row">
        {data.channels.filter(enabledSaved).map((c) => (
          <span key={c} className="test">
            <button onClick={() => test(c)}>Send test to {CHANNEL_LABEL[c] ?? c}</button>
            {testResult[c] && <span className="small"> {testResult[c]}</span>}
          </span>
        ))}
      </div>
    </section>
  );
}

function Password() {
  const [current, setCurrent] = useState("");
  const [next, setNext] = useState("");
  const [done, setDone] = useState(false);
  const { busy, error, run } = useAction();
  const save = () => run(async () => {
    await api.post("/password", { current, new: next });
    setCurrent(""); setNext(""); setDone(true);
  });
  return (
    <section className="card section">
      <h2>Admin password</h2>
      <div className="form-row">
        <label>Current password<input type="password" value={current} onChange={(e) => setCurrent(e.target.value)} autoComplete="current-password" /></label>
        <label>New password<input type="password" value={next} onChange={(e) => setNext(e.target.value)} autoComplete="new-password" minLength={10} /></label>
        <button onClick={save} disabled={busy || !current || next.length < 10}>Change password</button>
      </div>
      {done && <p className="notice">Password changed. Other sessions were signed out.</p>}
      <ErrorText>{error}</ErrorText>
    </section>
  );
}
