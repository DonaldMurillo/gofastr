"use client";

import { FormEvent, useRef, useState } from "react";
import { Eye, EyeOff } from "lucide-react";
import { toast } from "sonner";
import type { WorkspaceSettings } from "@/lib/store";

export function SettingsForm({ initial }: { initial: WorkspaceSettings }) {
  const [name, setName] = useState(initial.workspace_name);
  const [region, setRegion] = useState(initial.region);
  const [email, setEmail] = useState(initial.alerts_email);
  const [apiKey, setApiKey] = useState(initial.api_key);
  const [maintDate, setMaintDate] = useState(initial.maintenance_date);
  const [showKey, setShowKey] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [status, setStatus] = useState<string | null>(null);
  const nameRef = useRef<HTMLInputElement>(null);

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
        api_key: apiKey,
        maintenance_date: maintDate,
      }),
    });
    const body = (await res.json()) as { error?: string; message?: string };
    if (!res.ok) {
      setError(body.error || "Invalid form submission.");
      nameRef.current?.focus();
      return;
    }
    setStatus(body.message || "Settings saved.");
    toast.success("Settings saved");
  }

  return (
    <>
      <form
        className="mt-5 flex flex-col gap-4 max-w-lg"
        onSubmit={onSubmit}
        noValidate
        data-bench-form="1"
      >
        <div className="flex flex-col gap-1">
          <label htmlFor="f-ws" className="text-sm font-medium">
            Workspace name
          </label>
          <input
            ref={nameRef}
            id="f-ws"
            name="workspace_name"
            type="text"
            value={name}
            onChange={(e) => setName(e.target.value)}
            aria-invalid={error ? "true" : "false"}
            required
            data-bench-input="workspace_name"
            className="rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 px-3 py-2 text-sm aria-[invalid=true]:border-red-600"
          />
          {error && (
            <p className="text-sm text-red-600 dark:text-red-400" role="alert" data-bench-form-error="1">
              {error}
            </p>
          )}
        </div>
        <div className="flex flex-col gap-1">
          <label htmlFor="f-reg" className="text-sm font-medium">
            Default region
          </label>
          <select
            id="f-reg"
            name="region"
            value={region}
            onChange={(e) => setRegion(e.target.value)}
            className="rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 px-3 py-2 text-sm"
          >
            <option value="us-east">US East</option>
            <option value="eu-west">EU West</option>
            <option value="ap-south">AP South</option>
          </select>
        </div>
        <div className="flex flex-col gap-1">
          <label htmlFor="f-email" className="text-sm font-medium">
            Alerts email
          </label>
          <input
            id="f-email"
            name="alerts_email"
            type="text"
            value={email}
            onChange={(e) => setEmail(e.target.value)}
            data-bench-input="alerts_email"
            className="rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 px-3 py-2 text-sm"
          />
        </div>
        <div className="flex flex-col gap-1" data-bench-pw-wrap="1">
          <label htmlFor="f-api-key" className="text-sm font-medium">
            Webhook API key
          </label>
          <div className="flex gap-2">
            <input
              id="f-api-key"
              name="api_key"
              type={showKey ? "text" : "password"}
              value={apiKey}
              onChange={(e) => setApiKey(e.target.value)}
              data-bench-pw-input="1"
              className="flex-1 rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 px-3 py-2 text-sm"
            />
            <button
              type="button"
              data-bench-pw-toggle="1"
              aria-pressed={showKey ? "true" : "false"}
              onClick={() => setShowKey((v) => !v)}
              className="inline-flex items-center gap-1 rounded-md border border-slate-300 dark:border-slate-700 px-3 py-2 text-xs font-medium"
            >
              {showKey ? <EyeOff className="h-3.5 w-3.5" /> : <Eye className="h-3.5 w-3.5" />}
              <span>{showKey ? "Hide" : "Show"}</span>
            </button>
          </div>
        </div>
        <div className="flex flex-col gap-1">
          <label htmlFor="f-maint" className="text-sm font-medium">
            Next maintenance window
          </label>
          <input
            id="f-maint"
            name="maintenance_date"
            type="date"
            value={maintDate}
            onChange={(e) => setMaintDate(e.target.value)}
            className="rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 px-3 py-2 text-sm"
          />
        </div>
        <div>
          <button
            type="submit"
            className="rounded-md bg-teal-700 px-4 py-2 text-sm font-medium text-white hover:bg-teal-800"
          >
            Save Settings
          </button>
        </div>
      </form>
      {status && (
        <p className="text-sm font-medium text-emerald-700 dark:text-emerald-400 mt-3" role="status" data-bench-form-status="1">
          {status}
        </p>
      )}
    </>
  );
}
