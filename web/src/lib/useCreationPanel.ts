"use client";

import { useSearchParams } from "next/navigation";
import { useState } from "react";

// A setup shortcut may open a panel on arrival. Consume just its query
// parameter on close so refresh does not reopen a completed form.
export function useCreationPanel(key: "newAgent" | "newSquad" | "assign" | "connectModel") {
  // On client navigation the router already knows the destination when
  // React renders the page, before window.location has been updated.
  const value = useSearchParams().get(key);
  const [open, setOpen] = useState(key === "assign" ? Boolean(value) : value === "1" || (key === "newAgent" && value === "model"));

  function close() {
    setOpen(false);
    const url = new URL(window.location.href);
    if (url.searchParams.has(key)) {
      url.searchParams.delete(key);
      window.history.replaceState(null, "", url);
    }
  }

  return { open, value, show: () => setOpen(true), close };
}
