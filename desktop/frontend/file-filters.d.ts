export function fileFilters(refresh: () => void, defaultKind?: string, kinds?: [string, string][]): {
  type: HTMLSelectElement;
  controls: HTMLDivElement;
  reset: () => void;
  since: () => string;
};
