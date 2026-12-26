import type {Directory, FileEntry, SpaceReport} from './ui.js';

type Library = {id: string; name: string};
type Hit = FileEntry & {library: Library; Path: string; commit: string};
export function discover(host: HTMLElement, mode: string, api: {
  libraries(): Promise<Library[]>;
  read(id: string, head: string, path: string, offset: number): Promise<Directory>;
  thumbnail(file: Hit): Promise<string>;
  preview(file: Hit, items: Hit[]): void;
  folder(file: {library: Library; Path: string; commit?: string}): void;
  icon(file: Hit): SVGElement;
  space(id: string): Promise<SpaceReport>;
  size(id: string, commit: string): Promise<string>;
  manage(lib: Library): void;
}): void;
