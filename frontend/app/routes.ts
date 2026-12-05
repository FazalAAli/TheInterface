import { type RouteConfig, index, route } from "@react-router/dev/routes";

export default [
  index("routes/home.tsx"),
  route("meetings", "routes/meetings.tsx"),
  route("meetings/:id", "routes/meeting.tsx"),
  route("commands", "routes/commands.tsx"),
] satisfies RouteConfig;
