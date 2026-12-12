import { AdminRoute } from "./routes/AdminRoute";
import { ConsoleRoute } from "./routes/ConsoleRoute";
import { currentRouteIsConsole, currentRouteIsSetup } from "./lib/paths";
import { SetupRoute } from "./routes/SetupRoute";

export function App() {
  if (currentRouteIsSetup()) {
    return <SetupRoute />;
  }
  if (currentRouteIsConsole()) {
    return <ConsoleRoute />;
  }
  return <AdminRoute />;
}
