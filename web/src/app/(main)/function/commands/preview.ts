export function toolInput(raw: string): string {
  try {
    const obj = JSON.parse(raw) as unknown;
    if (obj && typeof obj === "object" && "command" in obj && typeof obj.command === "string") return obj.command;
    return JSON.stringify(obj, null, 2);
  } catch {
    return raw;
  }
}

export function toolPreview(raw: string): string {
  try {
    const obj = JSON.parse(raw) as unknown;
    if (obj && typeof obj === "object" && "command" in obj && typeof obj.command === "string") {
      return obj.command.replace(/\s+/g, " ").trim();
    }
    return JSON.stringify(obj);
  } catch {
    return raw.replace(/\s+/g, " ").trim();
  }
}

export function toolOutput(raw: string): string {
  try {
    return JSON.stringify(JSON.parse(raw), null, 2);
  } catch {
    return raw;
  }
}
