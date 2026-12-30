import { useEffect } from "react";
import { api, deviceName, type Alert } from "../api";
import { useLookups } from "../App";
import { Empty, ErrorText, PageHeader, fmtDateTime, useApi } from "../components/ui";

const TYPE_LABEL: Record<string, string> = {
  new_device: "New device",
  blocked: "Blocked",
  upstream_down: "DNS",
  disk: "Disk",
};

const TYPE_ICON: Record<string, string> = {
  new_device: "＋",
  blocked: "⛔",
  upstream_down: "⚠",
  disk: "⚠",
};

export default function Alerts() {
  const { deviceById, refresh } = useLookups();
  const { data: alerts, error } = useApi<Alert[]>("/alerts");

  // Opening the page marks everything as read.
  useEffect(() => {
    if (alerts?.some((a) => !a.read)) api.post("/alerts/read").then(refresh).catch(() => {});
  }, [alerts, refresh]);

  return (
    <>
      <PageHeader title="Alerts">
        <a className="button" href="#/settings">Notification settings</a>
      </PageHeader>
      <ErrorText>{error}</ErrorText>
      {alerts && alerts.length === 0 ? (
        <Empty>No alerts yet.</Empty>
      ) : (
        <ul className="alert-list">
          {(alerts ?? []).map((a) => (
            <li key={a.id} className={`card alert ${a.read ? "" : "alert-unread"}`}>
              <span className="alert-icon" aria-hidden>{TYPE_ICON[a.type] ?? "•"}</span>
              <div>
                <div className="alert-meta">
                  <strong>{TYPE_LABEL[a.type] ?? a.type}</strong>
                  <span className="muted small">{fmtDateTime(a.ts)}</span>
                  {a.device_id > 0 && deviceById.has(a.device_id) && (
                    <a className="small" href={`#/history?device=${a.device_id}`}>{deviceName(deviceById.get(a.device_id))}</a>
                  )}
                  {!a.read && <span className="tag">new</span>}
                </div>
                <p>{a.message}</p>
              </div>
            </li>
          ))}
        </ul>
      )}
    </>
  );
}
