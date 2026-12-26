export function bindMoves(root: Element, selected: (name: string) => boolean, move: (name: string, destination: string) => void): void;
export function paintFolder(icon: SVGElement, appearance?: string): void;
export function customizeFolder(name: string, appearance: string | undefined, save: (value: string) => Promise<void>): void;
