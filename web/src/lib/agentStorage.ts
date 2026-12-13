// Client-side helpers for the S-138 agent storage field. These mirror the
// control-plane validation (control-plane/internal/domain/storage_size.go)
// so the form can fail fast with a friendly message; the server stays the
// authority and re-validates every value (including the platform max).

export const STORAGE_PRESETS = ["1Gi", "2Gi", "5Gi", "10Gi"];

export const DEFAULT_AGENT_STORAGE_SIZE = "2Gi";

// Kubernetes-style quantity: positive decimal number + binary/decimal suffix.
const STORAGE_QTY_RE = /^(\d+(?:\.\d+)?)(Ki|Mi|Gi|Ti|Pi|Ei|K|M|G|T|P|E)$/;

export function isValidStorageSize(value: string): boolean {
  const v = value.trim();
  if (!STORAGE_QTY_RE.test(v)) {
    return false;
  }
  return parseFloat(v) > 0;
}

// storageDisplay renders the allocated size for detail/list views:
// "off" when durable storage is disabled, otherwise the recorded size
// (falling back to the platform default for older rows).
export function storageDisplay(enabled?: boolean, size?: string): string {
  if (!enabled) {
    return "off";
  }
  const trimmed = (size ?? "").trim();
  return trimmed !== "" ? trimmed : DEFAULT_AGENT_STORAGE_SIZE;
}

// S-416: the Settings form edits the size in GiB, as the design shows. A
// Gi quantity shows as its bare number ("10Gi" → "10"); anything else
// ("500Mi", "1G") shows as stored, so no value is ever rewritten on load.
const GIB_RE = /^(\d+(?:\.\d+)?)Gi$/;
const PLAIN_NUMBER_RE = /^\d+(?:\.\d+)?$/;

export function storageSizeInput(size: string): string {
  const m = GIB_RE.exec(size.trim());
  return m ? m[1] : size;
}

// storageSizeFromInput is the inverse: a bare number is GiB ("5" → "5Gi");
// a value with its own unit is kept as typed (and validated as usual).
export function storageSizeFromInput(value: string): string {
  const v = value.trim();
  return PLAIN_NUMBER_RE.test(v) ? `${v}Gi` : value;
}

// storageInputIsGiB: the input holds a number of GiB (or nothing yet), so
// the "GiB" unit beside it is true.
export function storageInputIsGiB(size: string): boolean {
  const v = size.trim();
  return v === "" || GIB_RE.test(v);
}
