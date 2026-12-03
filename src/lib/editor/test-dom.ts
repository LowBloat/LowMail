/**
 * A DOM for the editor's unit tests (the editor runs in the browser). Imported
 * first by the test files, so the globals exist before the modules under test
 * are evaluated, and loading them is not counted in any test's time.
 */
import { Window } from "happy-dom";

const window = new Window({ url: "https://lowmail.test/" });
const g = globalThis as Record<string, unknown>;
g.window = window;
g.document = window.document;
g.DOMParser = window.DOMParser;
g.Node = window.Node;
g.HTMLElement = window.HTMLElement;
g.Element = window.Element;
g.navigator = window.navigator;
g.getComputedStyle = window.getComputedStyle.bind(window);
