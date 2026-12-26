// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Numerics;
using Microsoft.UI.Composition;
using Microsoft.UI.Xaml.Hosting;
using Microsoft.UI.Xaml.Media;

namespace Fleet.App.Controls;

/// <summary>
/// Everything that moves in the app. Things are where they belong at once, only the way there is
/// shown, by the compositor and not by the window's own thread. Who wants no motion gets none.
/// </summary>
internal static class Motion
{
    public const int Row = 140, Tab = 160, Page = 160, Side = 220;

    private static Compositor? made;
    private static Compositor Compositor => made ??= CompositionTarget.GetCompositorForCurrentThread();
    /// <summary>Fast at first, then it settles; nothing goes too far and comes back.</summary>
    private static CompositionEasingFunction Ease => Compositor.CreateCubicBezierEasingFunction(new Vector2(0.2f, 0), new Vector2(0, 1));

    private static Visual? Of(UIElement? item)
    {
        if (item is null) return null;
        ElementCompositionPreview.SetIsTranslationEnabled(item, true);
        return ElementCompositionPreview.GetElementVisual(item);
    }

    private static void Move(Visual visual, Vector3 from, int time)
    {
        var way = Compositor.CreateVector3KeyFrameAnimation();
        way.InsertKeyFrame(0, from);
        way.InsertKeyFrame(1, Vector3.Zero, Ease);
        way.Duration = TimeSpan.FromMilliseconds(time);
        visual.StartAnimation("Translation", way);
    }

    private static void Fade(Visual visual, float from, float to, int time)
    {
        var fade = Compositor.CreateScalarKeyFrameAnimation();
        fade.InsertKeyFrame(0, from);
        fade.InsertKeyFrame(1, to, Compositor.CreateLinearEasingFunction());
        fade.Duration = TimeSpan.FromMilliseconds(time);
        visual.StartAnimation("Opacity", fade);
    }

    /// <summary>Something new appears from a little beside its place. Without motion it only fades in.</summary>
    public static void Enter(UIElement? item, double x, double y, int time)
    {
        if (Of(item) is not { } visual) return;
        if (Paint.Moves && (x != 0 || y != 0)) Move(visual, new Vector3((float)x, (float)y, 0), time);
        Fade(visual, 0, 1, Paint.Moves ? time : 100);
    }

    /// <summary>Glides to its place from beside it.</summary>
    public static void Come(UIElement item, double x, int time) { if (Paint.Moves && Of(item) is { } visual) Move(visual, new Vector3((float)x, 0, 0), time); }

    /// <summary>Turns around its middle as long as it is there.</summary>
    public static void Spin(UIElement item, float middle)
    {
        if (!Paint.Moves || Of(item) is not { } visual) return;
        visual.CenterPoint = new Vector3(middle, middle, 0);
        var turn = Compositor.CreateScalarKeyFrameAnimation();
        turn.InsertKeyFrame(1, 360, Compositor.CreateLinearEasingFunction());
        turn.Duration = TimeSpan.FromSeconds(0.9);
        turn.IterationBehavior = AnimationIterationBehavior.Forever;
        visual.StartAnimation("RotationAngleInDegrees", turn);
    }

    /// <summary>What is said about something else now.</summary>
    public static void Refresh(UIElement? item) { if (Of(item) is { } visual) Fade(visual, 0.25f, 1, 120); }

    /// <summary>Leaves to the side; then it can go.</summary>
    public static void Leave(UIElement item, double x, int time, Action gone)
    {
        if (!Paint.Moves || Of(item) is not { } visual) { gone(); return; }
        var batch = Compositor.CreateScopedBatch(CompositionBatchTypes.Animation);
        var way = Compositor.CreateVector3KeyFrameAnimation();
        way.InsertKeyFrame(1, new Vector3((float)x, 0, 0), Ease);
        way.Duration = TimeSpan.FromMilliseconds(time);
        visual.StartAnimation("Translation", way);
        batch.End();
        batch.Completed += (_, _) => gone();
    }

    /// <summary>
    /// A mark that belongs to one of several things, such as the line below a tab: the one at the
    /// new place comes from where the old one was, and takes its width along.
    /// </summary>
    public static void Glide(FrameworkElement? before, FrameworkElement? now, int time)
    {
        if (!Paint.Moves || before is null || now is null || ReferenceEquals(before, now) || !before.IsLoaded || !now.IsLoaded || now.ActualWidth < 1 || before.ActualWidth < 1 || Of(now) is not { } visual) return;
        var at = before.TransformToVisual(now).TransformPoint(default);
        Move(visual, new Vector3((float)at.X, (float)at.Y, 0), time);
        var stretch = (float)(before.ActualWidth / now.ActualWidth);
        if (Math.Abs(stretch - 1) < 0.01) return;
        var size = Compositor.CreateVector3KeyFrameAnimation();
        size.InsertKeyFrame(0, new Vector3(stretch, 1, 1));
        size.InsertKeyFrame(1, Vector3.One, Ease);
        size.Duration = TimeSpan.FromMilliseconds(time);
        visual.StartAnimation("Scale", size);
    }

    /// <summary>The part of a template with this name.</summary>
    public static FrameworkElement? Part(DependencyObject? item, string name)
    {
        if (item is null) return null;
        for (var i = 0; i < VisualTreeHelper.GetChildrenCount(item); i++)
        {
            var child = VisualTreeHelper.GetChild(item, i);
            if (child is FrameworkElement found && found.Name == name) return found;
            if (Part(child, name) is { } below) return below;
        }
        return null;
    }

    /// <summary>The line below the chosen tab, or the ground of the chosen one of a few, glides to the next.</summary>
    public static void Follow(SelectorBar bar)
    {
        FrameworkElement? last = null;
        bar.Loaded += (_, _) => last = Part(bar.SelectedItem, "PART_SelectionVisual");
        bar.SelectionChanged += (_, _) =>
        {
            var now = Part(bar.SelectedItem, "PART_SelectionVisual");
            Glide(last, now, Tab);
            last = now;
        };
    }

    /// <summary>The ground of the picked row glides to the next one, as long as one is picked at a time.</summary>
    public static void Follow(ListViewBase list)
    {
        object? last = null;
        long left = 0;
        list.SelectionChanged += (_, _) =>
        {
            // Another pick can come as none and then the new one. Only when it stays at none the way begins anew.
            if (list.SelectedItems.Count == 0) { left = Environment.TickCount64; return; }
            if (left > 0 && Environment.TickCount64 - left > 100) last = null;
            left = 0;
            var now = list.SelectedItems.Count == 1 ? list.SelectedItems[0] : null;
            if (last is not null && now is not null && !ReferenceEquals(last, now) && list.ContainerFromItem(last) is ListViewItem from && list.ContainerFromItem(now) is ListViewItem to) Glide(Part(from, "Ground"), Part(to, "Ground"), Row);
            last = now;
        };
    }
}

/// <summary>A number on its way to a new value: figures roll and gauges glide. All of them share one clock, which runs only while something moves.</summary>
internal sealed class Glide(Action<double> draw, int time = 300)
{
    private static readonly HashSet<Glide> Moving = [];
    private readonly Action<double> show = draw;
    private readonly int lasts = time;
    private double from, to;
    private long begun;

    public double Now { get; private set; }

    /// <summary>Goes there, or is there at once.</summary>
    public void To(double value, bool atOnce = false)
    {
        if (atOnce || !Paint.Moves || Math.Abs(value - Now) < 0.0005)
        {
            Moving.Remove(this);
            (Now, to) = (value, value);
            show(value);
            return;
        }
        if (value == to && Moving.Contains(this)) return;
        (from, to, begun) = (Now, value, Environment.TickCount64);
        if (Moving.Count == 0) CompositionTarget.Rendering += Tick;
        Moving.Add(this);
    }

    private static void Tick(object? sender, object args)
    {
        foreach (var one in Moving.ToList())
        {
            var part = Math.Clamp((Environment.TickCount64 - one.begun) / (double)one.lasts, 0, 1);
            one.Now = part >= 1 ? one.to : one.from + (one.to - one.from) * (1 - Math.Pow(1 - part, 3));
            if (part >= 1) Moving.Remove(one);
            one.show(one.Now);
        }
        if (Moving.Count == 0) CompositionTarget.Rendering -= Tick;
    }
}
