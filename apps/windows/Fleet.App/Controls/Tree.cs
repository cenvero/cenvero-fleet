// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Numerics;
using Microsoft.UI.Composition;
using Microsoft.UI.Xaml.Automation.Peers;
using Microsoft.UI.Xaml.Hosting;
using Microsoft.UI.Xaml.Input;
using Microsoft.UI.Xaml.Media;
using Microsoft.UI.Xaml.Shapes;
using Windows.System;
using Windows.System.Power;
using Path = Microsoft.UI.Xaml.Shapes.Path;

namespace Fleet.App.Controls;

/// <summary>How busy something is as a ring that closes, with the number in it, or the sign of what is wrong.</summary>
public sealed partial class Ring : Grid, IDrawn
{
    /// <summary>The thick arc needs a little room around the circle.</summary>
    private const double Size = 2 * TreeShape.Radius, Around = 2;
    private readonly Ellipse ground = new() { Width = Size, Height = Size };
    private readonly Path arc = new() { StrokeThickness = 2.4, StrokeStartLineCap = PenLineCap.Round, StrokeEndLineCap = PenLineCap.Round };
    private readonly TextBlock number = new() { FontSize = 11, HorizontalAlignment = HorizontalAlignment.Center, VerticalAlignment = VerticalAlignment.Center };
    private readonly StatusSign sign = new() { HorizontalAlignment = HorizontalAlignment.Center, Margin = new Thickness(0, 0, 0, 1) };
    private readonly Path cross = new() { Data = Paint.Shape("M13,13 L21,21 M21,13 L13,21"), StrokeThickness = 2, StrokeStartLineCap = PenLineCap.Round, StrokeEndLineCap = PenLineCap.Round };
    private readonly Glide glide;
    private Health health = Health.Pending;
    private string words = "";

    public Ring()
    {
        (Width, Height) = (Size + 2 * Around, Size + 2 * Around);
        AutomationProperties.SetAccessibilityView(this, AccessibilityView.Raw);
        glide = new(Arc);
        foreach (var part in new UIElement[] { ground, arc, number, sign, cross }) Children.Add(part);
        Redraw();
    }

    public void Show(Health now, double? share, bool atOnce = false)
    {
        health = now;
        words = share is { } s ? $"{Math.Round(s * 100)}" : "";
        glide.To(now == Health.Offline ? 0 : Math.Clamp(share ?? 0, 0, 1), atOnce);
        Redraw();
    }

    public void Redraw()
    {
        var (lost, warns) = (health == Health.Offline, health == Health.Attention);
        ground.Fill = Paint.Brush("Canvas");
        (ground.Stroke, ground.StrokeThickness) = (Paint.Brush(lost ? "InkRed" : "Line2"), lost ? 1.5 : 1);
        if (lost || health == Health.Pending) ground.StrokeDashArray = [2, 2.6]; else ground.StrokeDashArray = null;
        arc.Stroke = Paint.Brush(warns ? "InkAmber" : "InkText2");
        cross.Stroke = Paint.Brush("InkRed");
        (number.Text, number.Foreground) = (words, Paint.Brush("InkText2"));
        sign.Health = Health.Attention;
        (cross.Visibility, sign.Visibility, number.Visibility) = (See(lost), See(warns), See(!lost && !warns));
        static Visibility See(bool yes) => yes ? Visibility.Visible : Visibility.Collapsed;
    }

    private void Arc(double share)
    {
        if (share < 0.005) { arc.Data = null; return; }
        // A whole circle has no beginning and no end, so it stops just before.
        var angle = Math.Min(share, 0.999) * 2 * Math.PI;
        const double r = TreeShape.Radius, m = r + Around;
        arc.Data = Paint.Shape(FormattableString.Invariant($"M{m},{Around} A{r},{r} 0 {(share > 0.5 ? 1 : 0)} 1 {m + r * Math.Sin(angle):0.##},{m - r * Math.Cos(angle):0.##}"));
    }
}

/// <summary>
/// The fleet as a tree: this PC, its groups, their servers. Small signals run along the lines,
/// faster to a busy server and none to one that is lost. A click picks a server and opens a
/// group, a double-click or Return opens a server, the arrows go from one to the next.
/// </summary>
public sealed partial class FleetTree : UserControl, IDrawn
{
    private const int Steps = 28;
    /// <summary>One run of a signal; the pace of each line is a part of it.</summary>
    private const double Run = 3.4;
    private static readonly TimeSpan Settle = TimeSpan.FromMilliseconds(600);

    /// <summary>A circle with its line, and what was shown of it last.</summary>
    private sealed class Knob(string name, Button button, Ring? ring, Path line, double length)
    {
        public string Name => name;
        public Button Button => button;
        public Ring? Ring => ring;
        public Path Line => line;
        public double Length => length;
        public Path? Broken { get; init; }
        public Glide? Break { get; set; }
        public SpriteVisual? Signal { get; set; }
        public Health? Health { get; set; }
        public double Pace { get; set; }
        public double X { get; init; }
        public int Level { get; init; }
    }

    private readonly MainWindow main = MainWindow.Current;
    private readonly Canvas stage = new() { HorizontalAlignment = HorizontalAlignment.Left, XYFocusKeyboardNavigation = XYFocusKeyboardNavigationMode.Disabled };
    private readonly Canvas lines = new() { IsHitTestVisible = false }, signals = new() { IsHitTestVisible = false }, knobs = new();
    private readonly Border ground = new() { CornerRadius = new CornerRadius(10), Visibility = Visibility.Collapsed };
    private readonly List<Knob> all = [];
    private HashSet<string> seen = [];
    private TreeShape? shape;
    private string built = "";
    private ContainerVisual? running;
    private bool isAwake;

    public FleetTree()
    {
        // One stop of the Tab key; inside the arrows move.
        TabFocusNavigation = KeyboardNavigationMode.Once;
        IsTabStop = false;
        AutomationProperties.SetName(this, "Your servers as a tree");
        foreach (var layer in new UIElement[] { lines, signals, ground, knobs }) stage.Children.Add(layer);
        Content = stage;
        SizeChanged += (_, args) => { if (args.NewSize.Width != args.PreviousSize.Width) Show(); };
        KeyDown += Move;
        Loaded += (_, _) =>
        {
            main.ActiveChanged += Wake;
            PowerManager.EnergySaverStatusChanged += PowerChanged;
            Show();
            Wake(main.IsActive);
        };
        Unloaded += (_, _) =>
        {
            main.ActiveChanged -= Wake;
            PowerManager.EnergySaverStatusChanged -= PowerChanged;
            Wake(false);
        };
    }

    public void Redraw()
    {
        built = "";
        Show();
    }

    /// <summary>What is known now. Only another number of servers or another width builds it anew.</summary>
    public void Show()
    {
        if (ActualWidth < 1) return;
        var model = main.Model;
        List<(string Name, IReadOnlyList<string> Servers)> groups = [.. model.Servers.GroupBy(s => s.Group).Select(g => (g.Key, (IReadOnlyList<string>)[.. g.Select(s => s.Name)]))];
        var width = Math.Floor(ActualWidth);
        var now = $"{width} {string.Join('|', groups.Select(g => $"{g.Name}:{string.Join(',', g.Servers)}"))}";
        if (now != built)
        {
            built = now;
            shape = TreeShape.Of(groups, width);
            Build();
        }
        Visibility = shape is null ? Visibility.Collapsed : Visibility.Visible;
        foreach (var knob in all) Update(knob);
        Mark(main.Model.Marked);
        Wake(main.IsActive);
    }

    // Building

    private void Build()
    {
        foreach (var layer in new Panel[] { lines, knobs }) layer.Children.Clear();
        all.Clear();
        ElementCompositionPreview.SetElementChildVisual(signals, null);
        running = null;
        if (shape is not { } tree) return;
        (stage.Width, stage.Height) = (tree.Width, tree.Height);
        running = ElementCompositionPreview.GetElementVisual(signals).Compositor.CreateContainerVisual();
        ElementCompositionPreview.SetElementChildVisual(signals, running);
        // The first time everything is there at once, later what is new draws itself.
        var known = seen;
        seen = [.. tree.Groups.Select(g => "group:" + g.Name), .. tree.Groups.SelectMany(g => g.Servers).Select(s => s.Server)];
        foreach (var (g, group) in tree.Groups.Index())
        {
            var name = group.Name;
            var line = Line(group.Line, known.Count > 0 && !known.Contains("group:" + name), out var length);
            var ring = tree.IsFolded ? new Ring() : null;
            var button = tree.IsFolded ? Circle(ring!, $"{name}  {main.Model.In(name).Count}", group.X, TreeShape.RowFolded, tree.Step) : Pill(name, main.Model.In(name).Count, group.X, group.Width);
            button.Click += (_, _) => main.Go("group:" + name);
            var pace = Run / (2.6 + group.Servers.Count * 0.12);
            all.Add(new(name, button, ring, line, length) { X = group.X, Level = 1, Signal = Signal(group.Line, g * 0.23, pace), Pace = pace });
            foreach (var (i, leaf) in group.Servers.Index())
            {
                var server = leaf.Server;
                var way = Line(leaf.Line, known.Count > 0 && !known.Contains(server), out var far);
                var broken = new Path { Data = Paint.Shape(leaf.Line.Shape), Stroke = Paint.Brush("InkRed"), StrokeThickness = 1.2, StrokeDashArray = [1.7, 4], Opacity = 0 };
                lines.Children.Add(broken);
                var circle = new Ring();
                var knob = Circle(circle, tree.HasNames ? server : "", leaf.X, TreeShape.RowServers, tree.Step);
                knob.Click += (_, _) => main.Model.Mark([server]);
                knob.DoubleTapped += (_, _) => main.Open(server);
                knob.PreviewKeyDown += (_, args) => { if (args.Key == VirtualKey.Enter) { main.Open(server); args.Handled = true; } };
                knob.ContextRequested += (_, args) =>
                {
                    main.Model.Mark([server]);
                    Views.ServerMenu.For(main, [server]).ShowAt(knob);
                    args.Handled = true;
                };
                all.Add(new(server, knob, circle, way, far) { X = leaf.X, Level = 2, Broken = broken, Signal = Signal(leaf.Line, i * 0.77 % 3 / Run, 1), Pace = 1 });
            }
        }
        var here = Here(tree);
        all.Insert(0, new("", here, null, new Path(), 0) { X = tree.Width / 2, Level = 0 });
        foreach (var knob in all) knobs.Children.Add(knob.Button);
    }

    private Path Line(Curve curve, bool isNew, out double length)
    {
        length = curve.Even(2).Length;
        var line = new Path { Data = Paint.Shape(curve.Shape), Stroke = Paint.Brush("Line2"), StrokeThickness = 1.2 };
        lines.Children.Add(line);
        if (!isNew || !Paint.Moves) return line;
        var all = length / line.StrokeThickness + 1;
        line.StrokeDashArray = [all, all];
        line.StrokeDashOffset = all;
        var draw = new Glide(part => { if (part >= 1) line.StrokeDashArray = null; else line.StrokeDashOffset = all * (1 - part); }, (int)Settle.TotalMilliseconds);
        draw.To(1);
        return line;
    }

    private static Button Circle(Ring ring, string name, double x, double y, double step)
    {
        var words = new TextBlock { Text = name, Style = Paint.Style("Quiet"), FontSize = 12, Foreground = Paint.Brush("InkText2"), HorizontalAlignment = HorizontalAlignment.Center, TextTrimming = TextTrimming.CharacterEllipsis, TextWrapping = TextWrapping.NoWrap, MaxWidth = Math.Max(10, step - 2) };
        var wide = Math.Min(step - 2, 104);
        var button = new Button
        {
            Style = Paint.Style("QuietButton"), Padding = default, CornerRadius = new CornerRadius(10), Width = wide, Height = name.Length > 0 ? 72 : 48, FocusVisualMargin = default,
            HorizontalContentAlignment = HorizontalAlignment.Stretch, VerticalContentAlignment = VerticalAlignment.Top,
            Content = new StackPanel { Margin = new Thickness(0, 7, 0, 0), Spacing = 6, Children = { ring, words } },
        };
        words.Visibility = name.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        ring.HorizontalAlignment = HorizontalAlignment.Center;
        Canvas.SetLeft(button, x - wide / 2);
        Canvas.SetTop(button, y - TreeShape.Radius - 9);
        return button;
    }

    private static Button Pill(string name, int count, double x, double widest)
    {
        var words = new TextBlock { Style = Paint.Style("Label"), Foreground = Paint.Brush("InkText"), FontSize = 12.5, TextTrimming = TextTrimming.CharacterEllipsis, TextWrapping = TextWrapping.NoWrap, HorizontalAlignment = HorizontalAlignment.Center };
        words.Inlines.Add(new Microsoft.UI.Xaml.Documents.Run { Text = name });
        words.Inlines.Add(new Microsoft.UI.Xaml.Documents.Run { Text = $"  {count}", Foreground = Paint.Brush("InkText3"), FontWeight = Microsoft.UI.Text.FontWeights.Normal });
        words.Measure(new global::Windows.Foundation.Size(double.PositiveInfinity, 26));
        var wide = Math.Min(widest, Math.Max(104, words.DesiredSize.Width + 34));
        var button = new Button
        {
            Style = Paint.Style("SoftButton"), Width = wide, Height = 26, MinHeight = 26, Padding = new Thickness(10, 0, 10, 1), CornerRadius = new CornerRadius(13), Background = Paint.Brush("Canvas"), BorderBrush = Paint.Brush("Line2"),
            HorizontalContentAlignment = HorizontalAlignment.Center, Content = words,
        };
        Canvas.SetLeft(button, x - wide / 2);
        Canvas.SetTop(button, TreeShape.RowGroups - 13);
        return button;
    }

    /// <summary>This computer, with a small screen on which its pulse is seen.</summary>
    private Button Here(TreeShape tree)
    {
        const double wide = 116, high = 38;
        var ink = Paint.Brush("OnAccent");
        Path Part(string way, Brush brush, double thick) => new() { Data = Paint.Shape(way), Stroke = brush, StrokeThickness = thick, StrokeStartLineCap = PenLineCap.Round, StrokeEndLineCap = PenLineCap.Round, StrokeLineJoin = PenLineJoin.Round };
        var screen = new Grid { Width = 23, Height = 15, Children = { Part("M3.5,1 H19.5 V11 H3.5 Z M0.8,14 H22.2", ink, 1.5), Part("M6,6 H8.5 L10,3 L12,9 L13.500,6 H17", Paint.Brush("Signal"), 1.3) } };
        var button = new Button
        {
            Style = Paint.Style("AccentButton"), Width = wide, Height = high, CornerRadius = new CornerRadius(high / 2), Padding = new Thickness(0, 0, 0, 1),
            HorizontalContentAlignment = HorizontalAlignment.Center,
            Content = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 9, Children = { screen, new TextBlock { Text = "This PC", Style = Paint.Style("RowName"), Foreground = ink, FontWeight = Microsoft.UI.Text.FontWeights.SemiBold, VerticalAlignment = VerticalAlignment.Center } } },
        };
        button.Click += (_, _) => main.Go("settings");
        Canvas.SetLeft(button, tree.Width / 2 - wide / 2);
        Canvas.SetTop(button, tree.Top - high / 2);
        return button;
    }

    // What is shown of each

    private void Update(Knob knob)
    {
        var model = main.Model;
        if (knob.Level == 0)
        {
            var words = model.Online ? "This PC keeps the connection to all of them" : "This PC, connecting to Fleet again";
            ToolTipService.SetToolTip(knob.Button, words);
            AutomationProperties.SetName(knob.Button, words);
            return;
        }
        if (knob.Level == 1) { Group(knob); return; }
        if (model.Server(knob.Name) is not { } server) return;
        var insight = model.Insight(knob.Name);
        var health = server.Health == Health.Ok && insight is not null ? Health.Attention : server.Health;
        var isFirst = knob.Health is null;
        knob.Ring!.Show(health, server.Cpu, atOnce: isFirst);
        var problem = model.Trouble(server) ?? "";
        List<string> about = [server.Name];
        if (server.Doing.Length > 0 && health != Health.Offline) about.Add(server.Doing);
        if (problem.Length > 0) about.Add(problem);
        if (health != Health.Offline) about.Add($"CPU {server.Cpu.Percent()}, memory {server.Memory.Percent()}, disk {server.Disk.Percent()}");
        ToolTipService.SetToolTip(knob.Button, string.Join('\n', about));
        AutomationProperties.SetName(knob.Button, string.Join(", ", about));
        if (knob.Signal is { } signal)
        {
            var pace = Run / (Run - 2 * Math.Clamp(server.Cpu ?? 0, 0, 1));
            if (Math.Abs(pace - knob.Pace) > 0.02 && signal.TryGetAnimationController("Offset") is { } controller) controller.PlaybackRate = (float)pace;
            knob.Pace = pace;
        }
        if (health == knob.Health) return;
        var (lost, was) = (health == Health.Offline, knob.Health == Health.Offline);
        knob.Health = health;
        if (lost == was && !isFirst) return;
        // The line of a lost server fades to a broken red one; when it is back a signal runs down first.
        knob.Break ??= new Glide(part => (knob.Broken!.Opacity, knob.Line.Opacity) = (0.75 * part, 1 - part), 400);
        knob.Break.To(lost ? 1 : 0, isFirst);
        if (knob.Signal is { } own) own.IsVisible = !lost;
    }

    private void Group(Knob knob)
    {
        var servers = main.Model.In(knob.Name);
        int lost = servers.Count(s => s.Health == Health.Offline), warned = servers.Count(s => s.Health == Health.Attention || s.Health != Health.Offline && main.Model.Insight(s.Name) is not null);
        List<double> loads = [.. servers.Select(s => s.Cpu).OfType<double>()];
        var count = servers.Count == 1 ? "1 server" : $"{servers.Count} servers";
        var about = $"{knob.Name}, {count}{(lost > 0 ? $", {lost} unreachable" : "")}{(warned > 0 ? $", {warned} {(warned == 1 ? "needs" : "need")} a look" : "")}";
        ToolTipService.SetToolTip(knob.Button, about);
        AutomationProperties.SetName(knob.Button, $"Open the group {about}");
        var worst = lost > 0 ? Health.Offline : warned > 0 ? Health.Attention : Health.Ok;
        knob.Ring?.Show(worst, loads.Count > 0 ? loads.Average() : null, knob.Health is null);
        knob.Health = worst;
    }

    /// <summary>The ground of what is picked, which glides from one to the next.</summary>
    private void Mark(IReadOnlyCollection<string> marked)
    {
        var knob = marked.Count == 1 ? all.Find(k => k.Level == 2 && marked.Contains(k.Name)) : null;
        if (knob is null) { ground.Visibility = Visibility.Collapsed; return; }
        double x = Canvas.GetLeft(knob.Button), y = Canvas.GetTop(knob.Button), before = Canvas.GetLeft(ground);
        var moves = ground.Visibility == Visibility.Visible && before != x;
        (ground.Visibility, ground.Background, ground.Width, ground.Height) = (Visibility.Visible, Paint.Brush("RowChosen"), knob.Button.Width, knob.Button.Height);
        Canvas.SetLeft(ground, x);
        Canvas.SetTop(ground, y);
        if (moves) Motion.Come(ground, before - x, Motion.Row);
    }

    // Signals

    private SpriteVisual? Signal(Curve curve, double phase, double pace)
    {
        if (running is null || !Paint.Moves) return null;
        var compositor = running.Compositor;
        var color = Paint.Color("Signal");
        var glow = compositor.CreateRadialGradientBrush();
        glow.ColorStops.Add(compositor.CreateColorGradientStop(0, color));
        glow.ColorStops.Add(compositor.CreateColorGradientStop(0.34f, color));
        glow.ColorStops.Add(compositor.CreateColorGradientStop(0.46f, color.Fade(0.35)));
        glow.ColorStops.Add(compositor.CreateColorGradientStop(1, color.Fade(0)));
        var signal = compositor.CreateSpriteVisual();
        (signal.Size, signal.AnchorPoint, signal.Brush) = (new Vector2(11, 11), new Vector2(0.5f, 0.5f), glow);
        // The same way for all of them, each begins somewhere else on it.
        var (points, _) = curve.Even(Steps + 1);
        Vector3 At(double way)
        {
            var place = way * Steps;
            var i = Math.Min((int)place, Steps - 1);
            var part = (float)(place - i);
            return Vector3.Lerp(new((float)points[i].X, (float)points[i].Y, 0), new((float)points[i + 1].X, (float)points[i + 1].Y, 0), part);
        }
        phase -= Math.Floor(phase);
        var path = compositor.CreateVector3KeyFrameAnimation();
        var even = compositor.CreateLinearEasingFunction();
        for (var i = 0; i <= Steps; i++)
        {
            var time = (double)i / Steps;
            var over = phase + time;
            // At the end of the line it is at the beginning again, at once.
            var turn = 1 - phase;
            if (phase > 0 && i > 0 && turn > (double)(i - 1) / Steps && turn <= time)
            {
                path.InsertKeyFrame((float)Math.Max(0.0001, turn - 0.0002), At(1), even);
                path.InsertKeyFrame((float)Math.Min(0.9999, turn), At(0), even);
                if (time - turn < 0.0005) continue;
            }
            path.InsertKeyFrame((float)time, At(over > 1 ? over - 1 : over), even);
        }
        path.Duration = TimeSpan.FromSeconds(Run);
        path.IterationBehavior = AnimationIterationBehavior.Forever;
        running.Children.InsertAtTop(signal);
        signal.StartAnimation("Offset", path);
        if (signal.TryGetAnimationController("Offset") is { } controller) controller.PlaybackRate = (float)pace;
        return signal;
    }

    private void PowerChanged(object? sender, object args) => DispatcherQueue.TryEnqueue(() => Wake(main.IsActive));

    /// <summary>The signals run only while somebody can see them and nobody has asked for quiet.</summary>
    private void Wake(bool isActive)
    {
        var now = isActive && IsLoaded && main.Model.Online && PowerManager.EnergySaverStatus != EnergySaverStatus.On;
        foreach (var knob in all)
            if (knob.Signal?.TryGetAnimationController("Offset") is { } controller)
                if (now) controller.Resume(); else controller.Pause();
        isAwake = now;
    }

    /// <summary>Where the Tab key arrives: at what is picked, else at the top.</summary>
    internal Control? Stop => (all.Find(k => k.Level == 2 && main.Model.Marked.Contains(k.Name)) ?? all.FirstOrDefault())?.Button;

    /// <summary>For the test.</summary>
    internal bool IsAwake => isAwake;
    internal IEnumerable<Button> Knobs => all.Select(k => k.Button);

    // Arrows

    private void Move(object sender, KeyRoutedEventArgs args)
    {
        if (all.Find(k => ReferenceEquals(k.Button, args.OriginalSource)) is not { } from) return;
        IEnumerable<Knob> Row(int level) => all.Where(k => k.Level == level);
        var to = args.Key switch
        {
            VirtualKey.Left => Row(from.Level).Where(k => k.X < from.X).MaxBy(k => k.X),
            VirtualKey.Right => Row(from.Level).Where(k => k.X > from.X).MinBy(k => k.X),
            VirtualKey.Up => Row(from.Level - 1).MinBy(k => Math.Abs(k.X - from.X)),
            VirtualKey.Down => Row(from.Level + 1).MinBy(k => Math.Abs(k.X - from.X)),
            _ => null,
        };
        if (args.Key is not (VirtualKey.Left or VirtualKey.Right or VirtualKey.Up or VirtualKey.Down)) return;
        // Below the last row the list goes on.
        if (to is null && args.Key == VirtualKey.Down) return;
        to?.Button.Focus(FocusState.Keyboard);
        args.Handled = true;
    }
}
