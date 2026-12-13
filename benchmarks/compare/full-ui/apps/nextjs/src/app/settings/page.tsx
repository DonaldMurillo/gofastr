import { SettingsForm } from "@/components/SettingsForm";
import { getSettings } from "@/lib/store";

export const dynamic = "force-dynamic";

export default function SettingsPage() {
  const initial = getSettings();
  return (
    <div className="flex flex-col gap-5">
      <h1 className="text-2xl font-bold">Workspace Settings</h1>
      <div className="rounded-xl border border-slate-200 dark:border-slate-800 p-6">
        <h3 className="font-semibold">General</h3>
        <p className="text-sm text-slate-500 mt-1">
          Server-validated workspace configuration with accessible focus management and toast
          feedback.
        </p>
        <SettingsForm initial={initial} />
      </div>
    </div>
  );
}
