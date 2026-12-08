export function visibleFolderSizes(): {
  watch(row: Element, read: () => Promise<string>, show: (bytes?: string) => void): void;
  reset(): void;
};
