import { createContext, useCallback, useContext, useEffect, useMemo, useState, type FormEvent } from "react";
import { api, setCsrf, setUnauthorizedHandler, type Device, type Group, type Schedule, type Status } from "./api";
import { ErrorText, useAction } from "./components/ui";
import Live from "./pages/Live";
import Devices from "./pages/Devices";
import Groups from "./pages/Groups";
import Rules from "./pages/Rules";
import Schedules from "./pages/Schedules";
import History from "./pages/History";
import Alerts from "./pages/Alerts";
import Settings from "./pages/Settings";

// Lookups shared by every page: devices, groups, schedules, plus a refresh function.
interface Lookups {
  devices: Device[];
  groups: Group[];
  schedules: Schedule[];
  deviceById: Map<number, Device>;
  groupById: Map<number, Group>;
  refresh: () => Promise<void>;
}

const LookupContext = createContext<Lookups | null>(null);

export function useLookups(): Lookups {
  const v = useContext(LookupContext);
  if (!v) throw new Error("useLookups outside provider");
  return v;
}

const PAGES = [
  { id: "live", label: "Live", component: Live },
  { id: "devices", label: "Devices", component: Devices },
  { id: "groups", label: "Groups", component: Groups },
  { id: "rules", label: "Rules", component: Rules },
  { id: "schedules", label: "Schedules", component: Schedules },
  { id: "history", label: "History", component: History },
  { id: "alerts", label: "Alerts", component: Alerts },
  { id: "settings", label: "Settings", component: Settings },
] as const;

function currentPage(): string {
  const h = window.location.hash.replace(/^#\/?/, "").split("?")[0];
  return PAGES.some((p) => p.id === h) ? h : "live";
}

type AuthState = { kind: "loading" } | { kind: "setup" } | { kind: "login" } | { kind: "in"; username: string };

export default function App() {
  const [auth, setAuth] = useState<AuthState>({ kind: "loading" });

  const checkSession = useCallback(async () => {
    try {
      const s = await api.get<{ username: string; csrf: string }>("/session");
      setCsrf(s.csrf);
      setAuth({ kind: "in", username: s.username });
    } catch {
      try {
        const st = await api.get<{ needs_setup: boolean }>("/setup");
        setAuth({ kind: st.needs_setup ? "setup" : "login" });
      } catch {
        setAuth({ kind: "login" });
      }
    }
  }, []);

  useEffect(() => {
    setUnauthorizedHandler(() => setAuth({ kind: "login" }));
    checkSession();
  }, [checkSession]);

  if (auth.kind === "loading") return <div className="center-screen">Loading…</div>;
  if (auth.kind === "setup" || auth.kind === "login")
    return (
      <AuthForm
        setup={auth.kind === "setup"}
        onDone={(username, csrf) => {
          setCsrf(csrf);
          setAuth({ kind: "in", username });
        }}
      />
    );
  return <Shell username={auth.username} onLogout={() => setAuth({ kind: "login" })} />;
}

function AuthForm({ setup, onDone }: { setup: boolean; onDone: (username: string, csrf: string) => void }) {
  const [username, setUsername] = useState(setup ? "admin" : "");
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const { busy, error, run, setError } = useAction();

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (setup && password !== confirm) {
      setError("Passwords don't match.");
      return;
    }
    await run(async () => {
      const r = await api.post<{ username: string; csrf: string }>(setup ? "/setup" : "/login", { username, password });
      onDone(r.username, r.csrf);
    });
  };

  return (
    <div className="center-screen">
      <form className="card auth-card" onSubmit={submit}>
        <h1 className="brand">krushnet</h1>
        <p className="muted">{setup ? "Create the admin account to finish setup." : "Sign in to manage your network."}</p>
        <label>
          Username
          <input value={username} onChange={(e) => setUsername(e.target.value)} autoComplete="username" required autoFocus={!setup} />
        </label>
        <label>
          Password
          <input
            type="password"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            autoComplete={setup ? "new-password" : "current-password"}
            minLength={setup ? 10 : undefined}
            required
            autoFocus={setup}
          />
        </label>
        {setup && (
          <label>
            Confirm password
            <input type="password" value={confirm} onChange={(e) => setConfirm(e.target.value)} autoComplete="new-password" required />
          </label>
        )}
        {setup && <p className="hint">At least 10 characters. Anyone with this password can see browsing history and change rules.</p>}
        <ErrorText>{error}</ErrorText>
        <button className="primary" disabled={busy}>
          {setup ? "Create account" : "Sign in"}
        </button>
      </form>
    </div>
  );
}

function Shell({ username, onLogout }: { username: string; onLogout: () => void }) {
  const [page, setPage] = useState(currentPage);
  const [devices, setDevices] = useState<Device[]>([]);
  const [groups, setGroups] = useState<Group[]>([]);
  const [schedules, setSchedules] = useState<Schedule[]>([]);
  const [status, setStatus] = useState<Status | null>(null);

  useEffect(() => {
    const onHash = () => setPage(currentPage());
    window.addEventListener("hashchange", onHash);
    return () => window.removeEventListener("hashchange", onHash);
  }, []);

  const refresh = useCallback(async () => {
    const [d, g, s, st] = await Promise.all([
      api.get<Device[]>("/devices"),
      api.get<Group[]>("/groups"),
      api.get<Schedule[]>("/schedules"),
      api.get<Status>("/status"),
    ]);
    setDevices(d);
    setGroups(g);
    setSchedules(s);
    setStatus(st);
  }, []);

  useEffect(() => {
    refresh().catch(() => {});
    const t = setInterval(() => refresh().catch(() => {}), 30000);
    return () => clearInterval(t);
  }, [refresh]);

  const lookups = useMemo<Lookups>(
    () => ({
      devices,
      groups,
      schedules,
      deviceById: new Map(devices.map((d) => [d.id, d])),
      groupById: new Map(groups.map((g) => [g.id, g])),
      refresh,
    }),
    [devices, groups, schedules, refresh],
  );

  const logout = async () => {
    await api.post("/logout").catch(() => {});
    onLogout();
  };

  const Page = PAGES.find((p) => p.id === page)!.component;
  const upstreamDown = status?.upstreams.length ? status.upstreams.every((u) => !u.healthy) : false;

  return (
    <LookupContext.Provider value={lookups}>
      <div className="shell">
        <nav className="sidebar" aria-label="Main">
          <div className="brand">krushnet</div>
          <ul>
            {PAGES.map((p) => (
              <li key={p.id}>
                <a href={`#/${p.id}`} aria-current={p.id === page ? "page" : undefined}>
                  {p.label}
                  {p.id === "alerts" && status && status.unread_alerts > 0 && (
                    <span className="count" aria-label={`${status.unread_alerts} unread`}>
                      {status.unread_alerts}
                    </span>
                  )}
                </a>
              </li>
            ))}
          </ul>
          <div className="sidebar-foot">
            <span className="muted">{username}</span>
            <button className="link" onClick={logout}>
              Sign out
            </button>
          </div>
        </nav>
        <main className="content">
          {upstreamDown && (
            <div className="banner banner-critical" role="alert">
              ⚠ Upstream DNS is unreachable. Devices can't resolve names right now.
            </div>
          )}
          <Page />
        </main>
      </div>
    </LookupContext.Provider>
  );
}
