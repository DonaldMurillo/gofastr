import { SettingsForm } from "@/components/SettingsForm";
import { getSettings } from "@/lib/store";

export const dynamic = "force-dynamic";

export default function SettingsPage() {
  const initial = getSettings();
  return (
    <div className="stack">
      <h1>Workspace Settings</h1>
      <div className="card">
        <h3>General</h3>
        <p className="card-desc">Server-validated workspace configuration.</p>
        <SettingsForm initial={initial} />
      </div>
    </div>
  );
}
