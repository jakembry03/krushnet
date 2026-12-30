import { useState } from "react";
import { api, type Schedule } from "../api";
import { useLookups } from "../App";
import { DAY_NAMES, Empty, ErrorText, PageHeader, daysLabel, hhmmToMin, minToHHMM, useAction } from "../components/ui";

const PRESETS: { label: string; days: number }[] = [
  { label: "Every day", days: 0x7f },
  { label: "School nights", days: 0b0011111 },
  { label: "Weekdays", days: 0b0111110 },
  { label: "Weekends", days: 0b1000001 },
];

const blank = { id: 0, name: "", days: 0b0011111, start_min: 21 * 60, end_min: 7 * 60 };

export default function Schedules() {
  const { schedules, refresh } = useLookups();
  const [form, setForm] = useState<Schedule>(blank);
  const { busy, error, run } = useAction();

  const save = () =>
    run(async () => {
      if (form.id) await api.put(`/schedules/${form.id}`, form);
      else await api.post("/schedules", form);
      setForm(blank);
      await refresh();
    });
  const remove = (s: Schedule) => {
    if (!confirm(`Delete schedule "${s.name}"? Rules that use it are deleted too.`)) return;
    run(async () => {
      await api.del(`/schedules/${s.id}`);
      await refresh();
    });
  };
  const toggleDay = (i: number) => setForm((f) => ({ ...f, days: f.days ^ (1 << i) }));
  const overnight = form.end_min < form.start_min;

  return (
    <>
      <PageHeader title="Schedules" />
      <p className="muted">A schedule is a weekly time window. Attach it to a rule to make the rule apply only during that window, for example blocking games on school nights after 9pm.</p>
      <ErrorText>{error}</ErrorText>
      {schedules.length === 0 ? (
        <Empty>No schedules yet.</Empty>
      ) : (
        <div className="table-wrap">
          <table>
            <thead><tr><th>Name</th><th>Days</th><th>Time</th><th aria-label="Actions" /></tr></thead>
            <tbody>
              {schedules.map((s) => (
                <tr key={s.id}>
                  <td>{s.name}</td>
                  <td>{daysLabel(s.days)}</td>
                  <td className="mono">
                    {s.start_min === s.end_min ? "All day" : `${minToHHMM(s.start_min)}–${minToHHMM(s.end_min)}${s.end_min < s.start_min ? " (next day)" : ""}`}
                  </td>
                  <td className="actions">
                    <button className="link" onClick={() => setForm(s)}>Edit</button>
                    <button className="link danger" onClick={() => remove(s)}>Delete</button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      <section className="card form-card section">
        <h2>{form.id ? `Edit "${form.name}"` : "New schedule"}</h2>
        <div className="form-row">
          <label className="grow">
            Name
            <input value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} placeholder="Bedtime" maxLength={60} />
          </label>
          <label>
            From
            <input type="time" value={minToHHMM(form.start_min)} onChange={(e) => setForm({ ...form, start_min: hhmmToMin(e.target.value) })} />
          </label>
          <label>
            Until
            <input type="time" value={minToHHMM(form.end_min)} onChange={(e) => setForm({ ...form, end_min: hhmmToMin(e.target.value) })} />
          </label>
        </div>
        <fieldset className="days">
          <legend>Days the window starts on</legend>
          {DAY_NAMES.map((d, i) => (
            <label key={d} className="check">
              <input type="checkbox" checked={(form.days & (1 << i)) !== 0} onChange={() => toggleDay(i)} /> {d}
            </label>
          ))}
          <span className="presets">
            {PRESETS.map((p) => (
              <button key={p.label} type="button" className="link" onClick={() => setForm({ ...form, days: p.days })}>{p.label}</button>
            ))}
          </span>
        </fieldset>
        <p className="hint small">
          {form.start_min === form.end_min
            ? "Same start and end time means the whole day."
            : overnight
              ? `Runs overnight: starts ${minToHHMM(form.start_min)} on the selected days and ends ${minToHHMM(form.end_min)} the next morning.`
              : `Runs ${minToHHMM(form.start_min)}–${minToHHMM(form.end_min)} on the selected days.`}
        </p>
        <div className="form-row">
          <button className="primary" onClick={save} disabled={busy || !form.name.trim() || !form.days}>{form.id ? "Save changes" : "Create schedule"}</button>
          {form.id > 0 && <button onClick={() => setForm(blank)}>Cancel</button>}
        </div>
      </section>
    </>
  );
}
