"use client";

import { FormEvent, useState } from "react";
import type { WorkspaceSettings } from "@/lib/store";
import styles from "@/app/settings/settings.module.css";

export function SettingsForm({ initial }: { initial: WorkspaceSettings }) {
  const [name, setName] = useState(initial.workspace_name);
  const [region, setRegion] = useState(initial.region);
  const [email, setEmail] = useState(initial.alerts_email);
  const [error, setError] = useState<string | null>(null);
  const [status, setStatus] = useState<string | null>(null);

  async function onSubmit(e: FormEvent) {
    e.preventDefault();
    setError(null);
    setStatus(null);
    const res = await fetch("/api/settings", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        workspace_name: name,
        region,
        alerts_email: email,
      }),
    });
    const body = (await res.json()) as { error?: string; message?: string };
    if (!res.ok) {
      setError(body.error || "Invalid form submission.");
      return;
    }
    setStatus(body.message || "Settings saved.");
  }

  return (
    <>
      <form className="stack" style={{ marginTop: "1rem" }} onSubmit={onSubmit} noValidate data-bench-form="1">
        <div className={styles.field}>
          <label htmlFor="f-ws">Workspace name</label>
          <input
            id="f-ws"
            name="workspace_name"
            type="text"
            value={name}
            onChange={(e) => setName(e.target.value)}
            aria-invalid={error ? "true" : "false"}
            required
            data-bench-input="workspace_name"
          />
          {error && (
            <p className={styles.fieldError} role="alert" data-bench-form-error="1">
              {error}
            </p>
          )}
        </div>
        <div className={styles.field}>
          <label htmlFor="f-reg">Default region</label>
          <select id="f-reg" name="region" value={region} onChange={(e) => setRegion(e.target.value)}>
            <option value="us-east">US East</option>
            <option value="eu-west">EU West</option>
            <option value="ap-south">AP South</option>
          </select>
        </div>
        <div className={styles.field}>
          <label htmlFor="f-email">Alerts email</label>
          <input
            id="f-email"
            name="alerts_email"
            type="text"
            value={email}
            onChange={(e) => setEmail(e.target.value)}
            data-bench-input="alerts_email"
          />
        </div>
        <div>
          <button type="submit" className="btn btn--primary">
            Save Settings
          </button>
        </div>
      </form>
      {status && (
        <p className={styles.formStatus} role="status" data-bench-form-status="1">
          {status}
        </p>
      )}
    </>
  );
}
