package chromedptest

import "fmt"

// WebMCPExecuteExpr builds an async expression that executes the WebMCP
// tool name with inputLiteral, retrying as a JSON string only on the
// browser's input-parsing refusal, and returns the result as JSON text.
func WebMCPExecuteExpr(name, inputLiteral string) string {
	return fmt.Sprintf(`(async () => {
		const mc = document.modelContext || navigator.modelContext;
		const tools = await mc.getTools();
		const tool = tools.find(t => t.name === %q);
		if (!tool) return JSON.stringify({error: "not registered"});
		const input = %s;
		try {
			return await mc.executeTool(tool, input);
		} catch (err) {
			if (err && err.name === 'UnknownError' && /parse input/.test(String(err.message))) {
				return mc.executeTool(tool, JSON.stringify(input));
			}
			throw err;
		}
	})()`, name, inputLiteral)
}
