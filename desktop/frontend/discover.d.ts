import type {DiscoveryPage, FileEntry, PhotoPage, SpaceReport} from './ui.js';

type Library = {id: string; name: string};
type Hit = FileEntry & {library: Library; Path: string; commit: string};
export function discover(host: HTMLElement, mode: string, api: {
  libraries(): Promise<Library[]>;
  discover(params: Record<string, string>, signal: AbortSignal): Promise<DiscoveryPage>;
  trashFiles(id: string, commit: string, paths: string[]): Promise<string>;
  photos(library: string, query: string, cursor: string, signal: AbortSignal): Promise<PhotoPage>;
  thumbnail(file: Hit): Promise<string>;
  preview(file: Hit, items: Hit[]): void;
  folder(file: {library: Library; Path: string; commit?: string}): void;
  icon(file: Hit): SVGElement;
  space(id: string): Promise<SpaceReport>;
  manage(lib: Library): void;
}): void;
