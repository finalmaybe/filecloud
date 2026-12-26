export function visibleItems(): {
  watch(row: Element, read: () => Promise<string>, show: (url?: string) => void): void;
  reset(): void;
};
export function visibleFolderSizes(): {
  watch(row: Element, read: () => Promise<string>, show: (bytes?: string) => void): void;
  reset(): void;
};
