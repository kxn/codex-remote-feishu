export type ProfileListItem = {
  id: string;
};

export function appendOrReplaceProfileItem<T extends ProfileListItem>(
  items: T[],
  item: T,
  previousID = item.id,
): T[] {
  const nextItems = items
    .filter((current) => current.id !== previousID || current.id === item.id)
    .map((current) => (current.id === item.id ? item : current));
  if (nextItems.some((current) => current.id === item.id)) {
    return nextItems;
  }
  return [...nextItems, item];
}

export function removeProfileItem<T extends ProfileListItem>(items: T[], targetID: string): T[] {
  return items.filter((item) => item.id !== targetID);
}

export function requiredProfileFieldMessage(value: string, label: string): string {
  const normalizedLabel = label.trim();
  const separator = /^[A-Za-z0-9]/.test(normalizedLabel) ? " " : "";
  return value.trim() ? "" : `请填写${separator}${normalizedLabel}。`;
}

export function maxProfileTextLengthMessage(value: string, maxChars: number, label: string): string {
  return value.length > maxChars ? `${label}最多 ${maxChars} 字符。` : "";
}

export type ProfileReferenceLike = {
  kind?: string;
  name?: string;
  reason?: string;
};

export function referenceKindLabel(value?: string): string {
  switch (value?.trim()) {
    case "active_instance":
    case "surface_desired":
    case "surface_actual":
    case "session":
    case "thread":
      return "会话";
    case "pending_headless":
      return "待启动";
    case "queue_item":
    case "active_queue_item":
    case "queued_request":
    case "queue":
      return "队列";
    case "bot_default":
      return "机器人";
    case "team_role":
      return "AI 团队角色";
    case "workspace":
      return "工作区";
    default:
      return "使用中";
  }
}

export function sanitizeReferenceName(value?: string): string {
  const text = value?.trim() || "";
  if (!text || text.includes("/") || text.includes("\\") || text.includes(":")) {
    return "";
  }
  return text;
}

export function referenceReasonLabel(value?: string): string {
  switch (value?.trim()) {
    case "profile_in_use":
    case "active_session":
      return "正在使用";
    case "pending_request":
      return "等待处理";
    default:
      return "";
  }
}

export function formatProfileReferenceLabel(reference: ProfileReferenceLike, includeReason = false): string {
  const parts = [referenceKindLabel(reference.kind), sanitizeReferenceName(reference.name)];
  if (includeReason) {
    parts.push(referenceReasonLabel(reference.reason));
  }
  return parts.filter(Boolean).join(" · ");
}
