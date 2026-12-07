import { redirect } from "next/navigation";

// T-12: the Squad Context tab was merged into the Settings tab. This
// route is kept only so existing deep links (/squads/<id>/prompt) keep
// working; it renders nothing and forwards to the Settings page, where
// the Squad Context section now lives.
export default async function SquadPromptRedirect({
  params,
}: {
  readonly params: Promise<{ id: string }>;
}) {
  const { id } = await params;
  redirect(`/squads/${id}/settings`);
}
