export function fileFilters(refresh: () => void): {
  type: HTMLSelectElement;
  controls: HTMLDivElement;
  reset: () => void;
  since: () => string;
};
